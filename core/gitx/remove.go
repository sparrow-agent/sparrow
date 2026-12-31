package gitx

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

// Removal is an immutable confirmation snapshot. Any file or directory
// metadata change since inspection invalidates it, including a clean rewrite.
type Removal struct {
	target TreeTarget
	origin Origin
	stamps version
}

func (p Removal) Tree() Worktree { return p.target.Tree }
func (p Removal) Origin() Origin { return p.origin }

func (o Origin) Removable() bool {
	return o.RootBirth != "" && o.GitBirth != "" && birth(o.Path) == o.RootBirth && birth(o.GitDir) == o.GitBirth && o.SameDirectories()
}

func (l WorktreeList) InspectRemoval(ctx context.Context, t Worktree, o Origin) (Removal, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p := Removal{TreeTarget{List: l, Tree: t, Origin: &o}, o, version{}}
	if t.Main || t.Path == l.Root || t.Locked || t.Prunable || t.Bare || t.Detached || t.Unavailable != "" || t.Branch == "" || strings.Trim(t.Head, "0") == "" {
		return p, errors.New("仅能移除其他未锁定、已关联 Git 分支的有效附加工作树")
	}
	if !o.Removable() || o.Path != t.Path || o.CommonDir != l.CommonDir || o.CommonID != l.pinned[2] || o.RootID != t.id {
		return p, errors.New("无法核实本应用的创建记录或目录身份")
	}
	if e := p.target.Check(ctx, t.Path); e != nil {
		return p, e
	}
	r, e := workspace.Open(t.Path)
	if e != nil {
		return p, e
	}
	defer r.Close()
	repo, e := Discover(ctx, r)
	if e != nil || repo.GitDir != o.GitDir || repo.pinned[1] != o.GitID {
		return p, ErrStale
	}
	bound := mutationContext(ctx, r, repo)
	if e = checkWriteConfig(bound, t.Path); e != nil {
		return p, e
	}
	if e = p.stamps.track(repo); e != nil {
		return p, e
	}
	if e = p.stamps.add(filepath.Join(repo.CommonDir, "refs", "heads", t.Branch), filepath.Join(repo.CommonDir, "packed-refs")); e != nil {
		return p, e
	}
	if e = p.checkAdmin(); e != nil {
		return p, e
	}
	if e = p.checkContents(bound, r, repo); e != nil {
		return p, e
	}
	return p, p.stamps.check()
}

func (p Removal) checkAdmin() error {
	return filepath.WalkDir(p.origin.GitDir, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, e := filepath.Rel(p.origin.GitDir, path)
		if e != nil {
			return e
		}
		switch rel {
		case ".", "refs", "logs":
			if !d.IsDir() {
				return ErrRestricted
			}
		case "HEAD", "ORIG_HEAD", "COMMIT_EDITMSG", "FETCH_HEAD", "commondir", "gitdir", "index", "logs/HEAD":
			if !d.Type().IsRegular() {
				return ErrRestricted
			}
		default:
			return fmt.Errorf("工作树管理目录存在额外内容 %q，请先检查", rel)
		}
		return p.stamps.add(path)
	})
}

// Compare raw disk bytes with the committed tree as well as the index.
// Clean filters, ignored files and assume-unchanged flags cannot hide data.
func (p Removal) checkContents(ctx context.Context, r *workspace.Root, repo Repository) error {
	dir := repo.Root
	isolated, _, cleanup, e := isolate(ctx, repo, dir, run)
	if e != nil {
		return e
	}
	defer cleanup()
	raw, e := run(isolated, dir, "ls-tree", "-rz", p.Tree().Head)
	if e != nil {
		return e
	}
	index, e := run(isolated, dir, "ls-files", "--stage", "-v", "-z")
	if e != nil {
		return e
	}
	var expected strings.Builder
	blobs := map[string]string{}
	executable := map[string]bool{}
	dirs := map[string]bool{}
	for rec := range strings.SplitSeq(raw, "\x00") {
		if rec == "" {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || !filepath.IsLocal(name) || filepath.Clean(name) != name || len(f) != 3 || f[1] != "blob" || !validID(f[2]) || (f[0] != "100644" && f[0] != "100755") {
			return fmt.Errorf("含子模块、符号链接或无法核实的条目 %q", name)
		}
		fmt.Fprintf(&expected, "H %s %s 0\t%s\x00", f[0], f[2], name)
		blobs[name] = f[2]
		executable[name] = f[0] == "100755"
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			dirs[parent] = true
		}
	}
	if index != expected.String() {
		return errors.New("暂存区有变化、冲突或特殊索引标记，请先检查 Git 状态")
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	e = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if e = p.stamps.add(filepath.Join(dir, name)); e != nil {
			return e
		}
		if name == "." || name == ".git" && d.Type().IsRegular() {
			return nil
		}
		if d.IsDir() && dirs[name] {
			return nil
		}
		id, ok := blobs[name]
		if !ok || !d.Type().IsRegular() {
			return fmt.Errorf("存在未跟踪、被忽略或无法核实的内容 %q", name)
		}
		f, e := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if e != nil {
			return e
		}
		defer f.Close()
		st, e := f.Stat()
		if e != nil || !st.Mode().IsRegular() {
			return ErrStale
		}
		if (st.Mode().Perm()&0100 != 0) != executable[name] {
			return fmt.Errorf("可执行权限已变化 %q", name)
		}
		h := sha256.New()
		if len(id) == 40 {
			h = sha1.New()
		}
		fmt.Fprintf(h, "blob %d\x00", st.Size())
		if n, e := io.Copy(h, io.LimitReader(checkedReader{ctx, f}, st.Size()+1)); e != nil || n != st.Size() || fmt.Sprintf("%x", h.Sum(nil)) != id {
			return fmt.Errorf("文件 %q 与提交的原始字节不同，请检查本地修改或换行转换设置", name)
		}
		delete(blobs, name)
		return nil
	})
	if e != nil {
		return e
	}
	if len(blobs) != 0 {
		return errors.New("工作树缺少已跟踪文件")
	}
	status, e := run(isolated, dir, "status", "--porcelain=v2", "--untracked-files=all", "--ignored", "-z")
	if e != nil {
		return e
	}
	if status != "" {
		return errors.New("工作树含未提交、未跟踪或被忽略的内容")
	}
	return r.Validate()
}

// Remove requires a fresh application occupancy check while admissions are
// excluded. External tools are not locked. Never force, prune or delete refs.
func (p Removal) Remove(ctx context.Context, unused func() error) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	l, t := p.target.List, p.Tree()
	if unused == nil || p.stamps == nil {
		return ErrInvalid
	}
	release, e := l.acquire(ctx)
	if e != nil {
		return e
	}
	defer release()
	if e = unused(); e != nil {
		return e
	}
	if e = p.stamps.check(); e != nil {
		return e
	}
	fresh, e := l.InspectRemoval(ctx, t, p.origin)
	if e != nil {
		return e
	}
	src, e := workspace.Open(l.Root)
	if e != nil {
		return e
	}
	defer src.Close()
	bound := mutationContext(ctx, src, l.Repository, t.Path, t.id, p.origin.GitDir, p.origin.GitID)
	if e = checkWriteConfig(bound, l.Root); e != nil {
		return e
	}
	if e = unused(); e != nil {
		return e
	}
	if e = p.stamps.check(); e != nil {
		return e
	}
	if e = fresh.stamps.check(); e != nil {
		return e
	}
	_, err := run(bound, l.Root, "worktree", "remove", "--", t.Path)
	verify, stop := context.WithTimeout(context.Background(), 12*time.Second)
	defer stop()
	list, e := Worktrees(verify, src)
	_, disk := os.Lstat(t.Path)
	if e != nil || !os.IsNotExist(disk) || list.CommonDir != l.CommonDir || list.pinned[2] != l.pinned[2] {
		return fmt.Errorf("未能确认移除结果，请刷新并检查 %s", t.Path)
	}
	for _, row := range list.Trees {
		if row.Path == t.Path {
			return errors.New("Git 仍登记此工作树，请刷新检查")
		}
	}
	if err != nil {
		return fmt.Errorf("Git 报错，目录和工作树登记已不存在。请核对现场，保留本地记录。%w", err)
	}
	return nil
}

type checkedReader struct {
	ctx context.Context
	io.Reader
}

func (r checkedReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.Reader.Read(p)
}
