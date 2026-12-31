// Package gitx provides bounded Git inspection and explicit worktree operations for an open workspace.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"github.com/sparrow-agent/sparrow/core/workspace"
	"io/fs"
	"os/exec"
	"strings"
	"time"
)

var (
	ErrSplitIndex = errors.New("分离索引仓库暂不支持隔离审查")
	ErrNoGit      = errors.New("未找到 Git，请检查环境诊断")
	ErrNoRepo     = errors.New("当前目录不属于 Git 仓库")
	ErrRestricted = errors.New("仓库配置可能调用外部程序，已停用变更审查")
	ErrStale      = errors.New("仓库或文件已变化，请刷新")
	ErrInvalid    = errors.New("Git 输出不完整或无法解析")
	ErrLimit      = errors.New("Git 输出超过限制")
)

type Repository struct {
	Root, CommonDir, GitDir, Prefix string
	pinned                          [4]string
}
type Snapshot struct {
	Repository
	Head, Branch string
	Files        []File
	identity     workspace.Identity
}
type File struct {
	Path, Original, XY                  string
	Net, Conflict, Submodule, Untracked bool
	head, index, work                   string
	headID, indexID                     string
}

func (f File) Staged() bool   { return !f.Untracked && len(f.XY) == 2 && f.XY[0] != '.' }
func (f File) Unstaged() bool { return !f.Untracked && len(f.XY) == 2 && f.XY[1] != '.' }

type capped struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (c *capped) Write(p []byte) (int, error) {
	if len(p) > c.limit-c.buf.Len() {
		c.overflow = true
		return 0, ErrLimit
	}
	return c.buf.Write(p)
}

type command func(context.Context, string, ...string) (string, error)

func run(ctx context.Context, dir string, args ...string) (string, error) {
	if e := ctx.Err(); e != nil {
		return "", e
	}
	git, e := exec.LookPath("git")
	if e != nil {
		return "", ErrNoGit
	}
	opts := []string{"--no-pager", "--literal-pathspecs", "--no-optional-locks", "--no-replace-objects", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false", "-c", "submodule.recurse=false", "-c", "maintenance.auto=false"}
	cmd, env, e := guarded(ctx, git, append(opts, args...))
	if e != nil {
		return "", e
	}
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="}
	out, diag := &capped{limit: 8 << 20}, &capped{limit: 64 << 10}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = out, diag
	cmd.WaitDelay = time.Second
	e = cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if out.overflow || diag.overflow {
		return "", ErrLimit
	}
	if e != nil {
		if cmd.ProcessState != nil {
			if cmd.ProcessState.ExitCode() == 125 {
				return "", workspace.ErrRootChanged
			}
			if cmd.ProcessState.ExitCode() == 1 && diag.buf.Len() == 0 && (args[0] == "symbolic-ref" || args[0] == "rev-parse" && args[1] == "--verify") {
				return "", nil
			}
		}
		if strings.HasPrefix(diag.buf.String(), "fatal: not a git repository (or any of the parent directories)") {
			return "", ErrNoRepo
		}
		return "", errors.New("Git 无法读取仓库，请检查权限和配置")
	}
	return out.buf.String(), nil
}

func Discover(ctx context.Context, r *workspace.Root) (Repository, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	o, err := observe(r.Identity().Path)
	if err != nil {
		return Repository{}, err
	}
	defer o.close()
	repo, e := discover(bind(ctx, r), r, run)
	if e == nil && o.changed() {
		return Repository{}, ErrStale
	}
	return repo, e
}
func discover(ctx context.Context, r *workspace.Root, execGit command) (Repository, error) {
	var repo Repository
	if e := r.Validate(); e != nil {
		return repo, e
	}
	dir := r.Identity().Path
	for _, q := range []struct {
		flag string
		dst  *string
	}{{"--show-toplevel", &repo.Root}, {"--show-prefix", &repo.Prefix}, {"--absolute-git-dir", &repo.GitDir}, {"--git-common-dir", &repo.CommonDir}} {
		v, e := execGit(ctx, dir, "rev-parse", "--path-format=absolute", q.flag)
		if e != nil {
			return repo, e
		}
		if !strings.HasSuffix(v, "\n") {
			return repo, ErrInvalid
		}
		*q.dst = strings.TrimSuffix(v, "\n")
	}
	if repo.Root == "" || repo.GitDir == "" || repo.CommonDir == "" {
		return repo, ErrInvalid
	}
	for i, p := range repo.paths() {
		id, err := dirID(p)
		if err != nil {
			return repo, err
		}
		repo.pinned[i] = id
	}
	return repo, r.Validate()
}
func Status(ctx context.Context, r *workspace.Root) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	return status(ctx, r, run)
}
func status(ctx context.Context, r *workspace.Root, execGit command) (Snapshot, error) {
	o, err := observe(r.Identity().Path)
	if err != nil {
		return Snapshot{}, err
	}
	defer o.close()
	v := version{}
	if e := v.add(r.Identity().Path); e != nil {
		return Snapshot{}, e
	}
	ctx = bind(ctx, r)
	repo, e := discover(ctx, r, execGit)
	if e != nil {
		return Snapshot{}, e
	}
	if e = o.add(repo.paths()...); e != nil {
		return Snapshot{}, e
	}
	if e = v.track(repo); e != nil {
		return Snapshot{}, e
	}
	original := ctx
	s := Snapshot{Repository: repo, identity: r.Identity()}
	dir := s.identity.Path
	names, e := execGit(ctx, dir, "config", "--null", "--name-only", "--list")
	if e != nil {
		return Snapshot{}, e
	}
	for k := range strings.SplitSeq(names, "\x00") {
		k = strings.ToLower(k)
		if strings.HasPrefix(k, "filter.") || k == "core.worktree" || k == "core.alternaterefscommand" {
			return Snapshot{}, ErrRestricted
		}
	}
	ctx, branch, cleanup, e := isolate(ctx, repo, dir, execGit)
	if e != nil {
		return Snapshot{}, e
	}
	defer cleanup()
	raw, e := execGit(ctx, dir, "status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--untracked-files=all", "--ignore-submodules=dirty", "-z", "--", ".")
	if e != nil {
		return Snapshot{}, e
	}
	if e = parse(&s, raw); e != nil {
		return Snapshot{}, e
	}
	s.Branch = branch
	if s.Head != "" && len(s.Files) > 0 {
		net, e := execGit(ctx, dir, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=dirty", "--relative", "--name-only", "-z", s.Head, "--", ".")
		if e != nil {
			return Snapshot{}, e
		}
		if net != "" && !strings.HasSuffix(net, "\x00") {
			return Snapshot{}, ErrInvalid
		}
		changed := map[string]bool{}
		for n := range strings.SplitSeq(net, "\x00") {
			if n != "" {
				changed[n] = true
			}
		}
		for i, f := range s.Files {
			s.Files[i].Net = !f.Untracked && (changed[f.Path] || changed[f.Original])
		}
	}
	if e = rebuilt(ctx, r, &s, execGit); e != nil {
		return Snapshot{}, e
	}
	head, err := execGit(original, dir, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil || strings.TrimSuffix(head, "\n") != s.Head {
		return Snapshot{}, ErrStale
	}
	branchNow, err := execGit(original, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return Snapshot{}, err
	}
	if branchNow == "" {
		branchNow = "(detached)"
	}
	if strings.TrimSuffix(branchNow, "\n") != branch {
		return Snapshot{}, ErrStale
	}
	if err = v.check(); err != nil {
		return Snapshot{}, err
	}
	if o.changed() {
		return Snapshot{}, ErrStale
	}
	return s, r.Validate()
}

func local(prefix, p string) string {
	if !strings.HasPrefix(p, prefix) {
		return ""
	}
	p = strings.TrimPrefix(p, prefix)
	if p == "." || !fs.ValidPath(p) {
		return ""
	}
	for _, part := range strings.Split(p, "/") {
		if strings.EqualFold(part, ".git") {
			return ""
		}
	}
	return p
}
func parse(s *Snapshot, raw string) error {
	oid := false
	for raw != "" {
		rec, rest, ok := strings.Cut(raw, "\x00")
		if !ok || len(rec) < 3 || rec[1] != ' ' {
			return ErrInvalid
		}
		raw = rest
		var f File
		switch rec[0] {
		case '#':
			if v, yes := strings.CutPrefix(rec, "# branch.oid "); yes {
				oid = true
				if v != "(initial)" {
					if !validID(v) {
						return ErrInvalid
					}
					s.Head = v
				}
			}
			if v, yes := strings.CutPrefix(rec, "# branch.head "); yes {
				s.Branch = v
			}
			continue
		case '?':
			f.Path = local(s.Prefix, rec[2:])
			f.Untracked = true
			f.XY = "??"
		case '1', '2', 'u':
			n := 9
			if rec[0] == '2' {
				n = 10
			}
			if rec[0] == 'u' {
				n = 11
			}
			fields := strings.SplitN(rec, " ", n)
			if len(fields) != n || len(fields[1]) != 2 || len(fields[n-1]) == 0 {
				return ErrInvalid
			}
			f.XY = fields[1]
			f.Submodule = strings.HasPrefix(fields[2], "S")
			f.Conflict = rec[0] == 'u'
			f.Path = local(s.Prefix, fields[n-1])
			if !f.Conflict {
				f.head, f.index, f.work = fields[3], fields[4], fields[5]
				f.headID, f.indexID = fields[6], fields[7]
				if !validID(f.headID) || !validID(f.indexID) {
					return ErrInvalid
				}
			}
			if rec[0] == '2' {
				var old string
				old, raw, ok = strings.Cut(raw, "\x00")
				if !ok || old == "" {
					return ErrInvalid
				}
				f.Original = local(s.Prefix, old)
				if f.Original == "" {
					f.head = "000000"
					f.XY = "A" + f.XY[1:]
				} else if f.Path == "" {
					f.Path = f.Original
					f.Original = ""
					f.index = "000000"
					f.work = "000000"
					f.XY = "D."
				}
			}
		default:
			return ErrInvalid
		}
		if f.Path != "" {
			s.Files = append(s.Files, f)
		}
	}
	if !oid || s.Branch == "" {
		return ErrInvalid
	}
	return nil
}
func validID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}
