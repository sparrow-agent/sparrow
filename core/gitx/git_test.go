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
