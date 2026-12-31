package gitx

import (
	"os"
	"path/filepath"
	"strings"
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

func TestCreateFromProjectSubdirectory(t *testing.T) {
	d, g := repo(t)
	put(t, filepath.Join(d, "sub", "file"), "base")
	g("add", ".")
	g("commit", "-qm", "base")
	l, e := Worktrees(t.Context(), open(t, filepath.Join(d, "sub")))
	if e != nil || l.Prefix != "sub/" {
		t.Fatal(l, e)
	}
	parent, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	p, e := l.Plan(t.Context(), parent, "other", "topic")
	if e != nil {
		t.Fatal(e)
	}
	target, origin, e := p.Create(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	if target.List.Repository != l.Repository || origin.Path != p.Path() || target.Tree.Branch != "topic" {
		t.Fatal(target, origin)
	}
	report := p.residual(ErrStale).Error()
	if !strings.Contains(report, "已登记") || !strings.Contains(report, "分支存在") {
		t.Fatal(report)
	}
}

func TestRepositoryMarker(t *testing.T) {
	d := t.TempDir()
	put(t, filepath.Join(d, "HEAD"), "ordinary file")
	if inside, e := repositoryMarker(d); e != nil || inside {
		t.Fatal(inside, e)
	}
	for _, name := range []string{"objects", "refs"} {
		if e := os.Mkdir(filepath.Join(d, name), 0700); e != nil {
			t.Fatal(e)
		}
	}
	if inside, e := repositoryMarker(d); e != nil || !inside {
		t.Fatal(inside, e)
	}
	if _, e := repositoryMarker(filepath.Join(d, "HEAD")); e == nil {
		t.Fatal("expected path inspection error")
	}
}
