package gitx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCreateWorktree(t *testing.T) {
	d, g := repo(t)
	parent, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	put(t, filepath.Join(d, "file"), "base")
	g("add", ".")
	g("commit", "-qm", "base")
	put(t, filepath.Join(d, "file"), "dirty")
	hook := filepath.Join(d, ".git", "hooks", "post-checkout")
	put(t, hook, "#!/bin/sh\ntouch from-hook\n")
	if e = os.Chmod(hook, 0700); e != nil {
		t.Fatal(e)
	}
	list, e := Worktrees(t.Context(), open(t, d))
	if e != nil {
		t.Fatal(e)
	}
	for _, bad := range [][3]string{{parent, "..", "test"}, {parent, "a", "-bad"}, {parent, "a", list.Trees[0].Branch}, {list.Root, "a", "test"}} {
		if _, e = list.Plan(t.Context(), bad[0], bad[1], bad[2]); e == nil {
			t.Fatal(bad)
		}
	}
	g("config", "filter.x.smudge", "cat")
	if _, e = list.Plan(t.Context(), parent, "new tree", "topic/test"); e == nil {
		t.Fatal("filter accepted")
	}
	g("config", "--unset", "filter.x.smudge")
	p, e := list.Plan(t.Context(), parent, "new tree", "topic/test")
	if e != nil {
		t.Fatal(e)
	}
	target, origin, e := p.Create(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	if target.Tree.Branch != p.Branch() || origin.Path != p.Path() || origin.GitDir == "" {
		t.Fatal(target, origin)
	}
	if _, e = os.Stat(filepath.Join(p.Path(), "from-hook")); !os.IsNotExist(e) {
		t.Fatal("hook ran")
	}
	b, e := os.ReadFile(filepath.Join(p.Path(), "file"))
	if e != nil || string(b) != "base" {
		t.Fatal(string(b), e)
	}
	s, e := Status(t.Context(), open(t, p.Path()))
	if e != nil || len(s.Files) != 0 {
		t.Fatal(s, e)
	}
	if _, _, e = p.Create(t.Context()); e == nil {
		t.Fatal("duplicate creation")
	}
}

func TestConcurrentCreateAndStaleHead(t *testing.T) {
	d, g := repo(t)
	g("commit", "--allow-empty", "-qm", "base")
	parent, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	l, e := Worktrees(t.Context(), open(t, d))
	if e != nil {
		t.Fatal(e)
	}
	plans := make([]Creation, 2)
	for i, name := range []string{"one", "two"} {
		plans[i], e = l.Plan(t.Context(), parent, name, "same")
		if e != nil {
			t.Fatal(e)
		}
	}
	done := make(chan error, 2)
	for _, p := range plans {
		go func() { _, _, err := p.Create(t.Context()); done <- err }()
	}
	if a, b := <-done, <-done; (a == nil) == (b == nil) {
		t.Fatal(a, b)
	}
	entries, e := os.ReadDir(parent)
	if e != nil || len(entries) != 1 {
		t.Fatal(entries, e)
	}
	p, e := l.Plan(t.Context(), parent, "stale", "stale")
	if e != nil {
		t.Fatal(e)
	}
	g("commit", "--allow-empty", "-qm", "changed")
	if _, _, e = p.Create(t.Context()); e == nil {
		t.Fatal("stale HEAD accepted")
	}
	if _, e = os.Stat(p.Path()); !os.IsNotExist(e) {
		t.Fatal("unexpected directory")
	}
}
