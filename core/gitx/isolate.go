package gitx

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

type guardKey struct{}
type guard struct {
	cwd    string
	checks []string
	env    []string
}

// Verify the child's actual working directory after chdir, before exec.
// Only a fixed program is interpreted. All paths and Git arguments are argv.
func guarded(ctx context.Context, git string, args []string) (*exec.Cmd, []string, error) {
	g, ok := ctx.Value(guardKey{}).(guard)
	if !ok {
		return nil, nil, ErrRestricted
	}
	const script = `
while [ "$1" != -- ]; do
 case "$0" in
 darwin) id=$(/usr/bin/stat -Lf '%d:%i' "$1") || exit 125 ;;
 linux) id=$(/usr/bin/stat -Lc '%d:%i' "$1") || exit 125 ;;
 *) exit 125 ;;
 esac
 [ "$id" = "$2" ] || exit 125
 shift 2
done
shift
exec "$@"`
	argv := append([]string{"-c", script, runtime.GOOS, ".", g.cwd}, g.checks...)
	argv = append(argv, "--", git)
	return exec.CommandContext(ctx, "/bin/sh", append(argv, args...)...), g.env, nil
}
func (repo Repository) paths() []string {
	return []string{repo.Root, repo.GitDir, repo.CommonDir, filepath.Join(repo.CommonDir, "objects")}
}
func dirID(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", ErrRestricted
	}
	info, e := os.Lstat(p)
	if e != nil || !info.IsDir() {
		return "", ErrRestricted
	}
	st := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}
func bind(ctx context.Context, r *workspace.Root) context.Context {
	st := r.Identity().Info().Sys().(*syscall.Stat_t)
	return context.WithValue(ctx, guardKey{}, guard{cwd: fmt.Sprintf("%d:%d", st.Dev, st.Ino)})
}

// Data-reading commands see only a private Git directory. Do not copy local
// configuration, includes, hooks or refs. Pin HEAD to a resolved object.
func isolate(ctx context.Context, repo Repository, dir string, execGit command) (context.Context, string, func(), error) {
	format, e := execGit(ctx, dir, "rev-parse", "--show-object-format")
	if e != nil || format != "sha1\n" && format != "sha256\n" {
		return ctx, "", nil, ErrRestricted
	}
	shared, e := execGit(ctx, dir, "rev-parse", "--shared-index-path")
	if e != nil {
		return ctx, "", nil, e
	}
	if strings.TrimSpace(shared) != "" {
		return ctx, "", nil, ErrSplitIndex
	}
	head, e := execGit(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")
	if e != nil {
		return ctx, "", nil, e
	}
	head = strings.TrimSuffix(head, "\n")
	branch, e := execGit(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if e != nil {
		return ctx, "", nil, e
	}
	branch = strings.TrimSuffix(branch, "\n")
	if branch == "" {
		if head == "" {
			return ctx, "", nil, ErrInvalid
		}
		branch = "(detached)"
	}
	if head == "" {
		head = "ref: refs/heads/unborn"
	} else if !validID(head) {
		return ctx, "", nil, ErrInvalid
	}
	tmp, e := os.MkdirTemp("", "sparrow-review-")
	if e != nil {
		return ctx, "", nil, e
	}
	cleanup := func() { os.RemoveAll(tmp) }
	if e = os.Mkdir(filepath.Join(tmp, "refs"), 0700); e == nil {
		e = os.WriteFile(filepath.Join(tmp, "HEAD"), []byte(head+"\n"), 0600)
	}
	if e == nil && format == "sha256\n" {
		e = os.WriteFile(filepath.Join(tmp, "config"), []byte("[core]\n repositoryformatversion = 1\n[extensions]\n objectformat = sha256\n"), 0600)
	}
	if e != nil {
		cleanup()
		return ctx, "", nil, e
	}
	g := ctx.Value(guardKey{}).(guard)
	for i, p := range repo.paths() {
		g.checks = append(g.checks, p, repo.pinned[i])
	}
	opts, e := prepare(ctx, tmp, dir, repo, execGit)
	if e != nil {
		cleanup()
		return ctx, "", nil, e
	}
	g.env = []string{"GIT_DIR=" + tmp, "GIT_WORK_TREE=" + repo.Root, "GIT_OBJECT_DIRECTORY=" + filepath.Join(repo.CommonDir, "objects")}
	g.env = append(g.env, opts...)
	return context.WithValue(ctx, guardKey{}, g), branch, cleanup, nil
}
