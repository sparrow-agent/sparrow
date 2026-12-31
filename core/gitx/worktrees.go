package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

type Worktree struct {
	Path, Head, Branch                     string
	Main, Detached, Bare, Locked, Prunable bool
	LockReason, PruneReason, Unavailable   string
	id                                     string
}

type WorktreeList struct {
	Repository
	Trees  []Worktree
	source workspace.Identity
}

func parseTrees(raw string) ([]Worktree, error) {
	if !strings.HasSuffix(raw, "\x00\x00") {
		return nil, ErrInvalid
	}
	var trees []Worktree
	paths := map[string]bool{}
	for rec := range strings.SplitSeq(strings.TrimSuffix(raw, "\x00\x00"), "\x00\x00") {
		first, rest, ok := strings.Cut(rec, "\x00")
		p, has := strings.CutPrefix(first, "worktree ")
		if !ok || !has || !filepath.IsAbs(p) || paths[p] {
			return nil, ErrInvalid
		}
		paths[p] = true
		t := Worktree{Path: p, Main: len(trees) == 0}
		seen := map[string]bool{}
		for field := range strings.SplitSeq(rest, "\x00") {
			k, v, _ := strings.Cut(field, " ")
			if seen[k] {
				return nil, ErrInvalid
			}
			seen[k] = true
			switch k {
			case "HEAD":
				if !validID(v) {
					return nil, ErrInvalid
				}
				t.Head = v
			case "branch":
				t.Branch = strings.TrimPrefix(v, "refs/heads/")
				if t.Branch == "" || t.Branch == v {
					return nil, ErrInvalid
				}
			case "bare":
				t.Bare = true
			case "detached":
				t.Detached = true
			case "locked":
				t.Locked = true
				t.LockReason = v
			case "prunable":
				t.Prunable = true
				t.PruneReason = v
			default:
				return nil, ErrInvalid
			}
		}
		if !t.Bare && !t.Prunable && (t.Head == "" || t.Detached == (t.Branch != "")) {
			return nil, ErrInvalid
		}
		trees = append(trees, t)
	}
	return trees, nil
}

func displayable(p string) bool {
	return utf8.ValidString(p) && strings.IndexFunc(p, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

func (t *Worktree) inspect() {
	switch {
	case t.Bare:
		t.Unavailable = "裸仓库"
	case t.Prunable:
		t.Unavailable = "登记已失效"
	case !displayable(t.Path) || !displayable(t.Branch) || strings.TrimSpace(t.Path) != t.Path:
		t.Unavailable = "路径或分支无法准确显示"
	default:
		p, e := filepath.EvalSymlinks(t.Path)
		if e != nil {
			t.Unavailable = "目录不存在或不可访问"
			return
		}
		if p != t.Path {
			t.Unavailable = "路径含别名"
			return
		}
		t.id, e = dirID(p)
		if e != nil {
			t.Unavailable = "无法核实目录"
		}
	}
}

func Worktrees(ctx context.Context, r *workspace.Root) (WorktreeList, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	repo, e := Discover(ctx, r)
	if e != nil {
		return WorktreeList{}, e
	}
	raw, e := run(bind(ctx, r), r.Identity().Path, "worktree", "list", "--porcelain", "-z")
	if e != nil {
		return WorktreeList{}, fmt.Errorf("无法列出工作树，请检查 Git 是否支持 worktree list --porcelain -z 及仓库权限。%w", e)
	}
	trees, e := parseTrees(raw)
	if e != nil {
		return WorktreeList{}, e
	}
	found := false
	for i := range trees {
		if ctx.Err() != nil {
			return WorktreeList{}, ctx.Err()
		}
		trees[i].inspect()
		if trees[i].Path == repo.Root && trees[i].id == repo.pinned[0] {
			found = true
		}
	}
	again, e := Discover(ctx, r)
	if e != nil || !found || again != repo {
		return WorktreeList{}, ErrStale
	}
	return WorktreeList{repo, trees, r.Identity()}, nil
}

// Verify repeats enumeration and checks the destination's own Git metadata
// before the caller registers a project or routes a session.
func (l WorktreeList) Verify(ctx context.Context, t Worktree) error {
	if t.Unavailable != "" || t.id == "" {
		return errors.New("此工作树不可打开")
	}
	src, e := workspace.Open(l.source.Path)
	if e != nil {
		return e
	}
	defer src.Close()
	if !src.Identity().Same(l.source) {
		return ErrStale
	}
	fresh, e := Worktrees(ctx, src)
	if e != nil {
		return e
	}
	if fresh.Repository != l.Repository {
		return ErrStale
	}
	for _, item := range fresh.Trees {
		if item != t {
			continue
		}
		dst, e := workspace.Open(t.Path)
		if e != nil {
			return e
		}
		defer dst.Close()
		repo, e := Discover(ctx, dst)
		if e != nil || repo.Root != t.Path || repo.pinned[0] != t.id || repo.CommonDir != l.CommonDir || repo.pinned[2] != l.pinned[2] || verifyRefs(ctx, dst, repo, t) != nil {
			return ErrStale
		}
		return src.Validate()
	}
	return ErrStale
}

// A linked tree's .git can point to a sibling's administrative directory.
// CommonDir alone cannot distinguish that swap.
func matchesTree(repo Repository, t Worktree) bool {
	if t.Main {
		return repo.GitDir == repo.CommonDir
	}
	if filepath.Dir(repo.GitDir) != filepath.Join(repo.CommonDir, "worktrees") {
		return false
	}
	f, e := os.OpenFile(filepath.Join(repo.GitDir, "gitdir"), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return false
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() {
		return false
	}
	data, e := io.ReadAll(io.LimitReader(f, 65536))
	if e != nil || len(data) >= 65536 {
		return false
	}
	p := strings.TrimSuffix(string(data), "\n")
	if !filepath.IsAbs(p) {
		p = filepath.Join(repo.GitDir, p)
	}
	return p == filepath.Join(t.Path, ".git")
}

// TreeTarget accompanies a selection through project registration, window
// creation and the first use of a draft. It conveys no trust.
type TreeTarget struct {
	Origin *Origin
	List   WorktreeList
	Tree   Worktree
}

func (t *TreeTarget) Check(ctx context.Context, path string) error {
	if t == nil {
		return nil
	}
	if path != t.Tree.Path {
		return fmt.Errorf("实际工作目录为 %q，与所选工作树不符，请刷新", path)
	}
	if t.Origin != nil && (t.Origin.Path != path || !t.Origin.Matches(ctx)) {
		return ErrStale
	}
	return t.List.Verify(ctx, t.Tree)
}

func verifyRefs(ctx context.Context, r *workspace.Root, repo Repository, t Worktree) error {
	o, e := observe(repo.Root)
	if e != nil {
		return e
	}
	defer o.close()
	if e = o.add(repo.paths()...); e != nil {
		return e
	}
	v := version{}
	if e = v.add(filepath.Join(repo.GitDir, "HEAD"), filepath.Join(repo.CommonDir, "packed-refs"), filepath.Join(repo.Root, ".git"), filepath.Join(repo.GitDir, "gitdir")); e != nil {
		return e
	}
	if t.Branch != "" {
		if !filepath.IsLocal(t.Branch) || filepath.Clean(t.Branch) != t.Branch {
			return ErrInvalid
		}
		if e = v.add(filepath.Join(repo.CommonDir, "refs", "heads", t.Branch)); e != nil {
			return e
		}
	}
	ctx, cancel := context.WithTimeout(bind(ctx, r), 8*time.Second)
	defer cancel()
	ref, e := run(ctx, repo.Root, "symbolic-ref", "--quiet", "HEAD")
	expected := ""
	if !t.Detached {
		expected = "refs/heads/" + t.Branch + "\n"
	}
	if e != nil || ref != expected {
		return ErrStale
	}
	head, e := run(ctx, repo.Root, "rev-parse", "--verify", "--quiet", "HEAD")
	expected = t.Head + "\n"
	if strings.Trim(t.Head, "0") == "" {
		expected = ""
	}
	if e != nil || head != expected || !matchesTree(repo, t) || o.changed() || v.check() != nil {
		return ErrStale
	}
	return r.Validate()
}

// Handoff observes directory moves until a queued UI callback consumes the
// selection. The callback only polls a nonblocking event queue. A dropped
// callback releases its descriptors on timeout.
func (t *TreeTarget) Handoff(ctx context.Context, path string) (func() bool, error) {
	o, e := observe(t.Tree.Path)
	if e != nil {
		return nil, e
	}
	if e = o.add(t.List.CommonDir); e == nil {
		e = t.Check(ctx, path)
	} else {
		e = ErrStale
	}
	if e != nil {
		o.close()
		return nil, e
	}
	timer := time.AfterFunc(30*time.Second, o.close)
	return func() bool {
		if !timer.Stop() {
			return false
		}
		defer o.close()
		return !o.changed()
	}, nil
}
