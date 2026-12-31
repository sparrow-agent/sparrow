package gitx

import (
	"context"
	"errors"
	"github.com/sparrow-agent/sparrow/core/workspace"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func repo(t *testing.T) (string, func(...string)) {
	t.Helper()
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip(e)
	}
	d := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(args, e, string(out))
		}
	}
	git("init", "-q")
	git("config", "user.name", "test")
	git("config", "user.email", "a@example.org")
	return d, git
}
func put(t *testing.T, p, v string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(v), 0600); e != nil {
		t.Fatal(e)
	}
}
func open(t *testing.T, d string) *workspace.Root {
	t.Helper()
	r, e := workspace.Open(d)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { r.Close() })
	return r
}
func TestModes(t *testing.T) {
	d, g := repo(t)
	sub := filepath.Join(d, "sub")
	name := ":a b\nc"
	p := filepath.Join(sub, name)
	put(t, p, "base")
	put(t, filepath.Join(d, "outside"), "x")
	g("add", ".")
	g("commit", "-qm", "base")
	put(t, p, "stage")
	g("add", ".")
	put(t, p, "work")
	put(t, filepath.Join(d, "outside"), "y")
	r := open(t, sub)
	ctx := t.Context()
	snap, e := Status(ctx, r)
	if e != nil || len(snap.Files) != 1 || snap.Files[0].Path != name || snap.Files[0].XY != "MM" || !snap.Files[0].Net {
		t.Fatal(snap, e)
	}
	for _, tc := range []struct {
		m    Mode
		a, b string
	}{{Net, "base", "work"}, {Staged, "base", "stage"}, {Unstaged, "stage", "work"}} {
		v, e := Compare(ctx, r, snap, tc.m, name)
		if e != nil || v.Old.Text != tc.a || v.New.Text != tc.b {
			t.Fatal(tc, v, e)
		}
	}
	put(t, p, "base")
	snap, e = Status(ctx, r)
	if e != nil || len(snap.Files) != 1 || snap.Files[0].Net || snap.Files[0].XY != "MM" {
		t.Fatal(snap, e)
	}
	g("reset", "-q", "--hard")
	if _, e = Compare(ctx, r, snap, Staged, name); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
}
func TestUnbornAndNew(t *testing.T) {
	d, g := repo(t)
	put(t, filepath.Join(d, "a"), "")
	g("add", "a")
	put(t, filepath.Join(d, "b"), "test")
	r := open(t, d)
	ctx := t.Context()
	s, e := Status(ctx, r)
	if e != nil || s.Head != "" || len(s.Files) != 2 {
		t.Fatal(s, e)
	}
	v, e := Compare(ctx, r, s, Staged, "a")
	if e != nil || v.Old.Exists || !v.New.Exists {
		t.Fatal(v, e)
	}
	v, e = Compare(ctx, r, s, NewFile, "b")
	if e != nil || v.New.Text != "test" {
		t.Fatal(v, e)
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = Status(c, r); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	g("config", "filter.example.clean", "false")
	if _, e = Status(ctx, r); !errors.Is(e, ErrRestricted) {
		t.Fatal(e)
	}
}

func TestRenameDeletionAndWorktree(t *testing.T) {
	d, g := repo(t)
	put(t, filepath.Join(d, "before"), "text")
	g("add", ".")
	g("commit", "-qm", "base")
	other := filepath.Join(t.TempDir(), "other tree")
	g("worktree", "add", "--detach", other, "HEAD")
	r := open(t, d)
	ctx := t.Context()
	a, e := Discover(ctx, r)
	if e != nil {
		t.Fatal(e)
	}
	b, e := Status(ctx, open(t, other))
	if e != nil || b.CommonDir != a.CommonDir || b.GitDir == a.GitDir || b.Branch != "(detached)" {
		t.Fatal(b, e)
	}
	g("mv", "before", "after")
	s, e := Status(ctx, r)
	if e != nil || len(s.Files) != 1 || s.Files[0].Original != "before" {
		t.Fatal(s, e)
	}
	v, e := Compare(ctx, r, s, Net, "after")
	if e != nil || v.Old.Path != "before" || v.New.Text != "text" {
		t.Fatal(v, e)
	}
	g("rm", "-f", "after")
	s, e = Status(ctx, r)
	if e != nil {
		t.Fatal(e)
	}
	v, e = Compare(ctx, r, s, Staged, "before")
	if e != nil || v.New.Exists || v.Old.Text != "text" {
		t.Fatal(v, e)
	}
}
func TestConflictAndMalformed(t *testing.T) {
	for _, raw := range []string{"", "# branch.oid (initial)\x00# branch.head main\x001 bad\x00", "? truncated"} {
		if parse(&Snapshot{}, raw) == nil {
			t.Fatal(raw)
		}
	}
	if _, e := Status(t.Context(), open(t, t.TempDir())); !errors.Is(e, ErrNoRepo) {
		t.Fatal(e)
	}
	d, g := repo(t)
	p := filepath.Join(d, "a")
	commit := func(text string) { put(t, p, text); g("add", "."); g("commit", "-qm", text) }
	commit("zero")
	g("checkout", "-qb", "left")
	commit("one")
	g("checkout", "-qb", "right", "HEAD~")
	commit("two")
	cmd := exec.Command("git", "merge", "left")
	cmd.Dir = d
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if cmd.Run() == nil {
		t.Fatal("expected conflict")
	}
	s, e := Status(t.Context(), open(t, d))
	if e != nil || len(s.Files) != 1 || !s.Files[0].Conflict {
		t.Fatal(s, e)
	}
}

func TestRecreated(t *testing.T) {
	d, g := repo(t)
	p := filepath.Join(d, "a")
	put(t, p, "base")
	g("add", ".")
	g("commit", "-qm", "base")
	g("rm", "a")
	r := open(t, d)
	for _, content := range []string{"base", "different", ""} {
		put(t, p, content)
		s, e := Status(t.Context(), r)
		if e != nil {
			t.Fatal(e)
		}
		f, ok := s.Find("a")
		if !ok || f.Net != (content != "base") {
			t.Fatal(s)
		}
		v, e := Compare(t.Context(), r, s, Net, "a")
		if e != nil || f.Net && (!v.New.Exists || v.New.Text != content) {
			t.Fatal(v, e)
		}
		v, e = Compare(t.Context(), r, s, Staged, "a")
		if e != nil || v.New.Exists {
			t.Fatal(v, e)
		}
	}
}
func TestIsolated(t *testing.T) {
	d, g := repo(t)
	p := filepath.Join(d, "a")
	put(t, p, "base\n")
	put(t, filepath.Join(d, ".gitattributes"), "a text eol=crlf filter=example\n")
	g("add", ".")
	g("commit", "-qm", "base")
	put(t, p, "stage\n")
	g("add", "a")
	put(t, p, "base\r\n")
	r := open(t, d)
	inject := func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "status" {
			g("config", "filter.example.clean", "touch called && cat")
		}
		return run(ctx, dir, args...)
	}
	s, e := status(t.Context(), r, inject)
	if !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(d, "called")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("external filter ran")
	}
	g("config", "--unset", "filter.example.clean")
	s, e = Status(t.Context(), r)
	if e != nil {
		t.Fatal(e)
	}
	v, e := Compare(t.Context(), r, s, Net, "a")
	if e != nil || v.Warning == "" || v.Notice == "" {
		t.Fatal(v, e)
	}
}
func TestSwapBeforeExec(t *testing.T) {
	d, _ := repo(t)
	other, _ := repo(t)
	r := open(t, d)
	inject := func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] != "status" {
			return run(ctx, dir, args...)
		}
		if e := os.Rename(d, d+".old"); e != nil {
			t.Fatal(e)
		}
		defer os.Rename(d+".old", d)
		if e := os.Symlink(other, d); e != nil {
			t.Fatal(e)
		}
		defer os.Remove(d)
		return run(ctx, dir, args...)
	}
	if _, e := status(t.Context(), r, inject); !errors.Is(e, workspace.ErrRootChanged) {
		t.Fatal(e)
	}
}

func TestConfigAndExecutable(t *testing.T) {
	d, g := repo(t)
	p := filepath.Join(d, "a")
	put(t, p, "base\n")
	g("add", ".")
	g("commit", "-qm", "base")
	g("config", "core.filemode", "false")
	g("config", "core.autocrlf", "true")
	if e := os.Chmod(p, 0755); e != nil {
		t.Fatal(e)
	}
	put(t, filepath.Join(d, ".git/info/exclude"), "hidden\n")
	put(t, filepath.Join(d, "hidden"), "x")
	r := open(t, d)
	s, e := Status(t.Context(), r)
	if e != nil || len(s.Files) != 0 {
		t.Fatal(s, e)
	}
	g("config", "core.filemode", "true")
	g("rm", "-f", "a")
	put(t, p, "base\n")
	if e = os.Chmod(p, 0755); e != nil {
		t.Fatal(e)
	}
	s, e = Status(t.Context(), r)
	f, _ := s.Find("a")
	if e != nil || !f.Net || f.work != "100755" {
		t.Fatal(s, e)
	}
	g("add", "a")
	g("commit", "-qm", "exec")
	g("rm", "-f", "a")
	put(t, p, "base\n")
	if e = os.Chmod(p, 0755); e != nil {
		t.Fatal(e)
	}
	s, e = Status(t.Context(), r)
	f, _ = s.Find("a")
	if e != nil || f.Net || f.work != "100755" {
		t.Fatal(s, e)
	}
}
func TestMidStatusChanges(t *testing.T) {
	for _, step := range []string{"symbolic-ref", "diff", "status"} {
		t.Run(step, func(t *testing.T) {
			d, g := repo(t)
			p := filepath.Join(d, "a")
			put(t, p, "base")
			g("add", ".")
			g("commit", "-qm", "base")
			put(t, p, "changed")
			r := open(t, d)
			once := true
			inject := func(ctx context.Context, dir string, args ...string) (string, error) {
				if args[0] == step && once {
					once = false
					switch step {
					case "symbolic-ref":
						g("checkout", "-qb", "new")
					case "diff":
						g("add", ".")
					case "status":
						if e := os.Rename(d, d+".old"); e != nil {
							t.Fatal(e)
						}
						if e := os.Rename(d+".old", d); e != nil {
							t.Fatal(e)
						}
					}
				}
				return run(ctx, dir, args...)
			}
			if _, e := status(t.Context(), r, inject); !errors.Is(e, ErrStale) {
				t.Fatal(e)
			}
		})
	}
}

func TestAncestorSwap(t *testing.T) {
	parent := t.TempDir()
	p := filepath.Join(parent, "project")
	put(t, filepath.Join(p, "a"), "base")
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = p
	if e := cmd.Run(); e != nil {
		t.Fatal(e)
	}
	r := open(t, p)
	inject := func(ctx context.Context, dir string, args ...string) (string, error) {
		data, e := run(ctx, dir, args...)
		if args[0] == "status" {
			if err := os.Rename(parent, parent+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(parent+".old", parent); err != nil {
				t.Fatal(err)
			}
			data += "? other-repo\x00"
		}
		return data, e
	}
	if _, e := status(t.Context(), r, inject); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
}
func TestIndexFormats(t *testing.T) {
	d, g := repo(t)
	put(t, filepath.Join(d, "a"), "text")
	g("add", "a")
	g("update-index", "--split-index")
	if _, e := Status(t.Context(), open(t, d)); !errors.Is(e, ErrSplitIndex) {
		t.Fatal(e)
	}
	other := t.TempDir()
	cmd := exec.Command("git", "init", "--object-format=sha256", "-q")
	cmd.Dir = other
	if e := cmd.Run(); e != nil {
		t.Skip(e)
	}
	put(t, filepath.Join(other, "a"), "hello")
	cmd = exec.Command("git", "add", "a")
	cmd.Dir = other
	if e := cmd.Run(); e != nil {
		t.Fatal(e)
	}
	r := open(t, other)
	s, e := Status(t.Context(), r)
	if e != nil {
		t.Fatal(e)
	}
	v, e := Compare(t.Context(), r, s, Staged, "a")
	if e != nil || v.New.Text != "hello" {
		t.Fatal(v, e)
	}
}
