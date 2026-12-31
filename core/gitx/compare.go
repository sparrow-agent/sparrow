package gitx

import (
	"context"
	"errors"
	"fmt"
	"github.com/sparrow-agent/sparrow/core/workspace"
	"strings"
	"time"
	"unicode/utf8"
)

type Mode int

const (
	Net Mode = iota
	Staged
	Unstaged
	NewFile
)

func (m Mode) String() string {
	return [...]string{"HEAD → 磁盘", "HEAD → 暂存区", "暂存区 → 磁盘", "新文件"}[m]
}

type Side struct {
	Path, Text, ID, Mode string
	Exists               bool
}
type Comparison struct {
	Old, New Side
	Notice   string
	Warning  string
}

func (s Snapshot) Find(p string) (File, bool) {
	return s.lookup(p, false)
}
func (s Snapshot) lookup(p string, newOnly bool) (File, bool) {
	var fallback File
	for _, f := range s.Files {
		if f.Path == p && f.Untracked != newOnly {
			fallback = f
			continue
		}
		if f.Path == p {
			return f, true
		}
	}
	return fallback, fallback.Path != ""
}
func Compare(ctx context.Context, r *workspace.Root, s Snapshot, m Mode, p string) (result Comparison, err error) {
	o, err := observe(r.Identity().Path)
	if err != nil {
		return Comparison{}, err
	}
	defer o.close()
	if err = o.add(s.Repository.paths()...); err != nil {
		return Comparison{}, err
	}
	defer func() {
		if err == nil && o.changed() {
			result = Comparison{}
			err = ErrStale
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	versionStamp := version{}
	if e := versionStamp.add(r.Identity().Path); e != nil {
		return Comparison{}, e
	}
	if e := versionStamp.track(s.Repository); e != nil {
		return Comparison{}, e
	}
	var v Comparison
	f, ok := s.lookup(p, m == NewFile)
	if !ok || !r.Identity().Same(s.identity) || local("", p) != p || p == "" {
		return v, ErrStale
	}
	verify := func() error {
		cur, e := Status(ctx, r)
		if e != nil {
			return e
		}
		now, found := cur.lookup(p, m == NewFile)
		if !found || now != f || cur.Head != s.Head || cur.Repository != s.Repository || cur.Branch != s.Branch {
			return ErrStale
		}
		return nil
	}
	if e := verify(); e != nil {
		return v, e
	}
	switch {
	case f.Conflict:
		v.Notice = "合并冲突，请在外部解决后刷新"
	case f.Submodule:
		v.Notice = "子模块变更，不展开内容"
	case m == Net && s.Head == "":
		v.Notice = "尚无首次提交，无法与 HEAD 对比"
	case m == Net && !f.Net:
		v.Notice = "Git 规范化后无净变化"
	case m == NewFile && !f.Untracked || m == Staged && !f.Staged() || m == Unstaged && !f.Unstaged():
		return v, ErrStale
	}
	if m == Net || m == Unstaged {
		v.Warning = "磁盘侧为原始文本，Git 换行规范化可能使状态与文本差异不同"
	}
	if v.Notice != "" {
		return v, nil
	}
	ctx, _, cleanup, e := isolate(bind(ctx, r), s.Repository, s.identity.Path, run)
	if e != nil {
		return Comparison{}, e
	}
	defer cleanup()
	old := p
	if f.Original != "" {
		old = f.Original
	}
	head := Side{Path: old, Mode: f.head, ID: f.headID, Exists: f.head != "000000"}
	index := Side{Path: p, Mode: f.index, ID: f.indexID, Exists: f.index != "000000"}
	disk := Side{Path: p, Mode: f.work, Exists: f.Untracked || f.work != "000000"}
	switch m {
	case Net:
		v.Old, v.New = head, disk
	case Staged:
		v.Old, v.New = head, index
	case Unstaged:
		v.Old, v.New = index, disk
	case NewFile:
		v.New = disk
	default:
		return v, ErrInvalid
	}
	for _, side := range []*Side{&v.Old, &v.New} {
		if !side.Exists {
			continue
		}
		if side.Mode != "" && !strings.HasPrefix(side.Mode, "100") {
			v.Notice = "链接或特殊文件，仅展示状态"
			return v, nil
		}
		var e error
		if side.ID != "" {
			side.Text, e = run(ctx, s.identity.Path, "cat-file", "blob", side.ID)
			if e == nil {
				e = validateText(side.Text)
			}
		} else {
			var data workspace.Preview
			data, e = r.ReadPreview(ctx, p)
			if data.Truncated {
				e = ErrLimit
			}
			side.Text = data.Text
		}
		if e != nil {
			if errors.Is(e, workspace.ErrType) || errors.Is(e, workspace.ErrBinary) || errors.Is(e, workspace.ErrEncoding) || errors.Is(e, ErrLimit) {
				return Comparison{Notice: fmt.Sprintf("仅展示状态：%v", e)}, nil
			}
			return Comparison{}, e
		}
	}
	if e := verify(); e != nil {
		return Comparison{}, e
	}
	if m != Staged && disk.Exists {
		data, e := r.ReadPreview(ctx, p)
		if e != nil || data.Truncated || data.Text != v.New.Text {
			return Comparison{}, ErrStale
		}
	}
	if e := versionStamp.check(); e != nil {
		return Comparison{}, e
	}
	if v.Old.Text == v.New.Text {
		switch {
		case !v.Old.Exists:
			v.Notice = "新增空文件"
		case !v.New.Exists:
			v.Notice = "删除空文件"
		case v.Old.Mode != v.New.Mode:
			v.Notice = "文件权限变化"
		case old != p:
			v.Notice = "仅路径变化"
		default:
			v.Notice = "内容一致"
		}
	}
	return v, nil
}
func validateText(s string) error {
	if len(s) > 1<<20 || strings.Count(strings.TrimSuffix(s, "\n"), "\n") >= 20000 {
		return ErrLimit
	}
	if strings.IndexByte(s, 0) >= 0 {
		return workspace.ErrBinary
	}
	if !utf8.ValidString(s) {
		return workspace.ErrEncoding
	}
	for line := range strings.SplitSeq(s, "\n") {
		if len(line) > 64<<10 {
			return ErrLimit
		}
	}
	return nil
}

// A staged deletion may be followed by a separate untracked entry of the
// same name. Preserve both entries, but compare the recreated file for Net.
func rebuilt(ctx context.Context, r *workspace.Root, s *Snapshot, execGit command) error {
	untracked := map[string]bool{}
	for _, f := range s.Files {
		if f.Untracked {
			untracked[f.Path] = true
		}
	}
	for i := range s.Files {
		f := &s.Files[i]
		if !untracked[f.Path] || f.XY[0] != 'D' {
			continue
		}
		f.work = "special"
		if !strings.HasPrefix(f.head, "100") {
			continue
		}
		data, e := r.ReadPreview(ctx, f.Path)
		if e != nil || data.Truncated {
			continue
		}
		f.work = "100644"
		if data.Mode&0100 != 0 {
			f.work = "100755"
		}
		old, e := execGit(ctx, s.identity.Path, "cat-file", "blob", f.headID)
		if e == nil {
			f.Net = data.Text != old || f.head != f.work
		} else if !errors.Is(e, ErrLimit) {
			return e
		}
	}
	return ctx.Err()
}
