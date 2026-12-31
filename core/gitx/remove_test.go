package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProtectedRemoval(t *testing.T) {
	d, g := repo(t)
	put(t, filepath.Join(d, "file"), "base")
	put(t, filepath.Join(d, ".gitignore"), "ignored\n")
	g("add", ".")
	g("commit", "-qm", "base")
	parent, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	ctx := t.Context()
	src := open(t, d)
	l, e := Worktrees(ctx, src)
	if e != nil {
		t.Fatal(e)
	}
	p, e := l.Plan(ctx, parent, "other", "topic")
	if e != nil {
		t.Fatal(e)
	}
	target, o, e := p.Create(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !o.Removable() {
		t.Fatal(o)
	}
	inspect := func() (Removal, error) { return target.List.InspectRemoval(ctx, target.Tree, o) }
	if _, e = target.List.InspectRemoval(ctx, target.Tree, Origin{}); e == nil {
		t.Fatal("external")
	}
	first, e := inspect()
	if e != nil {
		t.Fatal(e)
	}
	if e = first.Remove(ctx, func() error { return errors.New("busy") }); e == nil {
		t.Fatal("busy target removed")
	}
	for _, name := range []string{"ignored", "unknown", "file"} {
		path := filepath.Join(o.Path, name)
		put(t, path, "local")
		if _, e = inspect(); e == nil {
			t.Fatal(name)
		}
		if e = os.Remove(path); e != nil {
			t.Fatal(e)
		}
	}
	put(t, filepath.Join(o.Path, "file"), "base")
	if e = first.Remove(ctx, func() error { return nil }); e == nil {
		t.Fatal("accepted stale confirmation")
	}
	g("-C", o.Path, "add", "file")
	put(t, filepath.Join(o.Path, "file"), "index")
	g("-C", o.Path, "add", "file")
	put(t, filepath.Join(o.Path, "file"), "base")
	if _, e = inspect(); e == nil {
		t.Fatal("staged")
	}
	g("-C", o.Path, "restore", "--staged", "file")
	g("worktree", "lock", o.Path)
	if _, e = inspect(); e == nil {
		t.Fatal("locked")
	}
	g("worktree", "unlock", o.Path)
	// A normal commit and local fetch leave per-worktree Git metadata.
	put(t, filepath.Join(o.Path, "file"), "committed")
	g("-C", o.Path, "commit", "-qam", "topic change")
	g("-C", o.Path, "fetch", "--no-tags", d, "HEAD")
	target.List, e = Worktrees(ctx, src)
	if e != nil {
		t.Fatal(e)
	}
	target.Tree = target.List.Trees[1]
	if target.Tree.Head == o.Head {
		t.Fatal("commit missing")
	}
	afterCommit, e := inspect()
	if e != nil {
		t.Fatal(e)
	}
	put(t, filepath.Join(o.GitDir, "COMMIT_EDITMSG"), "edited after confirmation")
	if e = afterCommit.Remove(ctx, func() error { return nil }); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
	clean, e := inspect()
	if e != nil {
		t.Fatal(e)
	}
	if e = clean.Remove(ctx, func() error { return nil }); e != nil {
		t.Fatal(e)
	}
	g("rev-parse", "--verify", "refs/heads/topic")
	g("merge-base", "--is-ancestor", target.Tree.Head, "refs/heads/topic")
	if _, e = os.Stat(filepath.Join(d, "file")); e != nil {
		t.Fatal(e)
	}
}
