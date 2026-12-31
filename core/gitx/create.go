package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

// Mutations of the same object and reference store share a gate across windows.
var mutations sync.Map

func (r Repository) acquire(ctx context.Context) (func(), error) {
	value, _ := mutations.LoadOrStore(r.pinned[2], make(chan struct{}, 1))
	gate := value.(chan struct{})
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type Creation struct {
	source                 TreeTarget
	branch, path, parentID string
}

func (p Creation) Path() string   { return p.path }
func (p Creation) Branch() string { return p.branch }
func (p Creation) Head() string   { return p.source.Tree.Head }

// Origin is persisted in the desktop project registry, outside the repository.
type Origin struct {
	Path, RootID, GitDir, GitID, CommonDir, CommonID, Branch, Head string
	RootBirth, GitBirth                                            string
}

func (l WorktreeList) Plan(ctx context.Context, parent, name, branch string) (Creation, error) {
	var p Creation
	for _, t := range l.Trees {
		if t.Path == l.Root {
			p.source = TreeTarget{List: l, Tree: t}
			break
		}
	}
	if strings.Trim(p.Head(), "0") == "" {
		return p, errors.New("当前工作树尚无提交")
	}
	if !displayable(name) || name == "" || strings.TrimSpace(name) != name || filepath.Base(name) != name || name == "." || name == ".." || strings.EqualFold(name, ".git") {
		return p, errors.New("请输入单个新目录名")
	}
	if !displayable(parent) || !filepath.IsAbs(parent) || filepath.Clean(parent) != parent {
		return p, errors.New("请选择真实的绝对父目录")
	}
	p.path = filepath.Join(parent, name)
	p.branch = branch
	var e error
	p.parentID, e = dirID(parent)
	if e != nil {
		return p, e
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return p, p.check(ctx)
}

func (p Creation) check(ctx context.Context) error {
	parent := filepath.Dir(p.path)
	actual, e := filepath.EvalSymlinks(parent)
	id, err := dirID(parent)
	if e != nil || err != nil || actual != parent || id != p.parentID {
		return errors.New("父目录含别名或已变化")
	}
	if _, e = os.Lstat(p.path); !os.IsNotExist(e) {
		return errors.New("目标必须是全新目录")
	}
	for dir := parent; ; dir = filepath.Dir(dir) {
		inside, err := repositoryMarker(dir)
		if err != nil {
			return fmt.Errorf("无法核对父目录 %s：%w", dir, err)
		}
		if inside {
			return errors.New("请在 Git 仓库以外选择父目录")
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	l := p.source.List
	fresh, e := p.enumerate(ctx)
	if e != nil {
		return e
	}
	for _, t := range fresh.Trees {
		if t.Path == p.path || strings.HasPrefix(p.path, t.Path+"/") || strings.HasPrefix(t.Path, p.path+"/") {
			return errors.New("目标与当前登记的工作树重叠")
		}
	}
	if e = p.source.Check(ctx, l.Root); e != nil {
		return e
	}
	r, e := workspace.Open(l.Root)
	if e != nil {
		return e
	}
	defer r.Close()
	ctx = bind(ctx, r)
	b := p.branch
	if b == "" || !displayable(b) || strings.HasPrefix(b, "-") || strings.EqualFold(b, "HEAD") || strings.TrimSpace(b) != b {
		return errors.New("无效的 Git 分支名")
	}
	if _, e = run(ctx, l.Root, "check-ref-format", "refs/heads/"+b); e != nil {
		return errors.New("无效的 Git 分支名")
	}
	ref, e := run(ctx, l.Root, "rev-parse", "--verify", "--quiet", "refs/heads/"+b)
	if e != nil || ref != "" {
		return errors.New("Git 分支已存在或无法核实")
	}
	for _, path := range []string{l.CommonDir, l.GitDir, filepath.Join(l.CommonDir, "worktrees"), filepath.Join(l.CommonDir, "refs"), filepath.Join(l.CommonDir, "refs", "heads")} {
		if _, e := os.Lstat(path); os.IsNotExist(e) {
			continue
		}
		if real, e := filepath.EvalSymlinks(path); e != nil || real != path {
			return errors.New("Git 元数据路径含别名或无法核实")
		}
	}
	return checkWriteConfig(ctx, l.Root)
}

func checkWriteConfig(ctx context.Context, dir string) error {
	keys, e := run(ctx, dir, "config", "--null", "--name-only", "--list")
	if e != nil {
		return e
	}
	for k := range strings.SplitSeq(strings.ToLower(keys), "\x00") {
		if strings.HasPrefix(k, "filter.") || strings.HasPrefix(k, "includeif.") || strings.HasPrefix(k, "include.") || (strings.HasPrefix(k, "submodule.") && k != "submodule.recurse") || strings.HasPrefix(k, "worktree.") {
			return errors.New("仓库包含过滤器、外部配置或暂不支持的检出设置，已停用工作树写入")
		}
		switch k {
		case "core.worktree", "core.alternaterefscommand", "core.attributesfile", "core.sparsecheckout", "core.splitindex", "extensions.worktreeconfig", "extensions.partialclone", "core.excludesfile":
			return errors.New("仓库包含过滤器、外部配置或暂不支持的检出设置，已停用工作树写入")
		}
	}
	return nil
}

func mutationContext(ctx context.Context, r *workspace.Root, repo Repository, extra ...string) context.Context {
	ctx = bind(ctx, r)
	g := ctx.Value(guardKey{}).(guard)
	for i, path := range repo.paths() {
		g.checks = append(g.checks, path, repo.pinned[i])
	}
	g.checks = append(g.checks, extra...)
	return context.WithValue(ctx, guardKey{}, g)
}

// Create reserves a new empty directory. Git registers it without checkout.
// Materialize the commit separately with an isolated config and no overwrite.
func (p Creation) Create(ctx context.Context) (TreeTarget, Origin, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return TreeTarget{}, Origin{}, gateErr
	}
	defer leave()
	var zero TreeTarget
	var origin Origin
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	repo := p.source.List.Repository
	release, e := repo.acquire(ctx)
	if e != nil {
		return zero, origin, e
	}
	defer release()
	if e = p.check(ctx); e != nil {
		return zero, origin, e
	}
	src, e := workspace.Open(repo.Root)
	if e != nil {
		return zero, origin, e
	}
	defer src.Close()
	parent := filepath.Dir(p.path)
	root, e := os.OpenRoot(parent)
	if e != nil {
		return zero, origin, e
	}
	defer root.Close()
	st, e := root.Stat(".")
	if e != nil {
		return zero, origin, e
	}
	info, e := os.Stat(parent)
	if e != nil || !os.SameFile(st, info) || root.Name() != parent {
		return zero, origin, ErrStale
	}
	if id, e := dirID(parent); e != nil || id != p.parentID {
		return zero, origin, ErrStale
	}
	if e = root.Mkdir(filepath.Base(p.path), 0700); e != nil {
		return zero, origin, e
	}
	id, e := dirID(p.path)
	if e != nil {
		return zero, origin, p.residual(e)
	}
	guarded := mutationContext(ctx, src, repo, parent, p.parentID, p.path, id)
	if e = verifyRefs(ctx, src, repo, p.source.Tree); e == nil {
		e = checkWriteConfig(guarded, repo.Root)
	}
	if e == nil {
		_, e = run(guarded, repo.Root, "worktree", "add", "--no-checkout", "-b", p.branch, "--", p.path, p.Head())
	}
	if e != nil {
		return zero, origin, p.residual(e)
	}
	dst, e := workspace.Open(p.path)
	if e != nil {
		return zero, origin, p.residual(e)
	}
	defer dst.Close()
	got, e := Discover(ctx, dst)
	if e != nil || got.Root != p.path || got.CommonDir != repo.CommonDir || got.pinned[2] != repo.pinned[2] || got.pinned[0] != id || !matchesTree(got, Worktree{Path: p.path}) {
		return zero, origin, p.residual(ErrStale)
	}
	if e = checkout(ctx, dst, got, p.Head()); e != nil {
		return zero, origin, p.residual(e)
	}
	list, e := p.enumerate(ctx)
	if e != nil {
		return zero, origin, p.residual(e)
	}
	for _, t := range list.Trees {
		if t.Path == p.path && t.id == id && t.Head == p.Head() && t.Branch == p.branch && list.Repository == repo && list.Verify(ctx, t) == nil {
			origin = Origin{p.path, id, got.GitDir, got.pinned[1], got.CommonDir, got.pinned[2], p.branch, p.Head(), birth(p.path), birth(got.GitDir)}
			return TreeTarget{List: list, Tree: t, Origin: &origin}, origin, nil
		}
	}
	return zero, origin, p.residual(ErrStale)
}

func checkout(ctx context.Context, r *workspace.Root, repo Repository, head string) error {
	ctx = bind(ctx, r)
	if e := checkWriteConfig(ctx, repo.Root); e != nil {
		return e
	}
	isolated, _, cleanup, e := isolate(ctx, repo, repo.Root, run)
	if e != nil {
		return e
	}
	defer cleanup()
	index := filepath.Join(repo.GitDir, "index")
	if _, e = os.Lstat(index); !os.IsNotExist(e) {
		return ErrStale
	}
	g := isolated.Value(guardKey{}).(guard)
	g.env = append(g.env, "GIT_INDEX_FILE="+index)
	isolated = context.WithValue(isolated, guardKey{}, g)
	if _, e = run(isolated, repo.Root, "read-tree", head); e != nil {
		return e
	}
	_, e = run(isolated, repo.Root, "checkout-index", "--all")
	return e
}

func (p Creation) residual(cause error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	disk := "目录状态未知"
	if _, e := os.Lstat(p.path); e == nil {
		disk = "目录存在"
	} else if os.IsNotExist(e) {
		disk = "目录不存在"
	}
	branch, registered := "分支状态未知", "登记状态未知"
	if src, e := workspace.Open(p.source.List.source.Path); e == nil {
		defer src.Close()
		if list, e := Worktrees(ctx, src); e == nil && list.Repository == p.source.List.Repository && src.Identity().Same(p.source.List.source) {
			registered = "未登记"
			for _, t := range list.Trees {
				if t.Path == p.path {
					registered = "已登记，请刷新后核对工作树内容"
					break
				}
			}
			if v, e := run(bind(ctx, src), src.Identity().Path, "rev-parse", "--verify", "--quiet", "refs/heads/"+p.branch); e == nil {
				branch = "分支不存在"
				if v != "" {
					branch = "分支存在"
				}
			}
		}
	}
	return fmt.Errorf("创建未完成，%s（%s，%s），%s（%s）。请先检查现场。%w", p.path, disk, registered, p.branch, branch, cause)
}

// Keep the original project's prefix and identity when refreshing. Mutation
// commands still run at the repository root, with a separate cwd guard.
func (p Creation) enumerate(ctx context.Context) (WorktreeList, error) {
	src, e := workspace.Open(p.source.List.source.Path)
	if e != nil {
		return WorktreeList{}, e
	}
	defer src.Close()
	if !src.Identity().Same(p.source.List.source) {
		return WorktreeList{}, ErrStale
	}
	list, e := Worktrees(ctx, src)
	if e != nil {
		return WorktreeList{}, e
	}
	if list.Repository != p.source.List.Repository {
		return WorktreeList{}, ErrStale
	}
	return list, nil
}

func repositoryMarker(dir string) (bool, error) {
	if _, e := os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(e) {
		return e == nil, e
	}
	for _, name := range []string{"HEAD", "objects", "refs"} {
		info, e := os.Stat(filepath.Join(dir, name))
		if os.IsNotExist(e) {
			return false, nil
		}
		if e != nil {
			return false, e
		}
		if (name == "HEAD" && !info.Mode().IsRegular()) || (name != "HEAD" && !info.IsDir()) {
			return false, nil
		}
	}
	return true, nil
}

// Matches checks the linked worktree's identity independently of its current
// branch and commit, which can legitimately change after creation.
func (o Origin) Matches(ctx context.Context) bool {
	if !o.SameDirectories() {
		return false
	}
	r, e := workspace.Open(o.Path)
	if e != nil {
		return false
	}
	defer r.Close()
	repo, e := Discover(ctx, r)
	return e == nil && repo.Root == o.Path && repo.CommonDir == o.CommonDir && repo.GitDir == o.GitDir && repo.pinned[0] == o.RootID && repo.pinned[1] == o.GitID && repo.pinned[2] == o.CommonID && matchesTree(repo, Worktree{Path: o.Path})
}
func (o Origin) SameDirectories() bool {
	for _, pair := range [][2]string{{o.Path, o.RootID}, {o.GitDir, o.GitID}, {o.CommonDir, o.CommonID}} {
		id, e := dirID(pair[0])
		if e != nil || id != pair[1] {
			return false
		}
		real, e := filepath.EvalSymlinks(pair[0])
		if e != nil || real != pair[0] {
			return false
		}
	}
	return true
}
