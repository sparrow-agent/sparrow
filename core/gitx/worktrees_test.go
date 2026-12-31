package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeNavigation(t *testing.T) {
	d, g := repo(t)
	put(t, filepath.Join(d, "sub", "f"), "a")
	g("add", ".")
	g("commit", "-qm", "base")
	other := filepath.Join(t.TempDir(), "other tree")
	g("worktree", "add", "--detach", other)
	g("worktree", "lock", "--reason", "keep\nthis", other)
	r := open(t, filepath.Join(d, "sub"))
	list, err := Worktrees(t.Context(), r)
	if err != nil || len(list.Trees) != 2 {
		t.Fatal(list, err)
	}
	main, linked := list.Trees[0], list.Trees[1]
	if list.Prefix != "sub/" || !main.Main || main.Branch == "" || linked.Main || !linked.Detached || !linked.Locked || linked.LockReason != "keep\nthis" {
		t.Fatal(list)
	}
	if e := list.Verify(t.Context(), linked); e != nil {
		t.Fatal(e)
	}
	reverse, e := Worktrees(t.Context(), open(t, other))
	if e != nil || reverse.CommonDir != list.CommonDir || reverse.Verify(t.Context(), main) != nil {
		t.Fatal(reverse, e)
	}
	g("worktree", "unlock", other)
	if e := list.Verify(t.Context(), linked); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
	if err := os.Rename(other, other+" moved"); err != nil {
		t.Fatal(err)
	}
	invalid, e := Worktrees(t.Context(), r)
	if e != nil || !invalid.Trees[1].Prunable || invalid.Trees[1].Unavailable == "" {
		t.Fatal(invalid, e)
	}
}

func TestWorktreePaths(t *testing.T) {
	for _, p := range []string{"/a\nb", "/a ", "/a\xff", "/a\u202eb"} {
		raw := "worktree " + p + "\x00HEAD " + strings.Repeat("a", 40) + "\x00detached\x00\x00"
		trees, e := parseTrees(raw)
		if e != nil || trees[0].Path != p {
			t.Fatal(trees, e)
		}
		trees[0].inspect()
		if trees[0].Unavailable == "" {
			t.Fatal(p)
		}
		for _, bad := range []string{raw[:len(raw)-1], raw + raw, "worktree relative\x00bare\x00\x00"} {
			if _, e := parseTrees(bad); e == nil {
				t.Fatal(bad)
			}
		}
	}
}

func TestRejectSiblingGitDir(t *testing.T) {
	d, g := repo(t)
	g("commit", "--allow-empty", "-qm", "base")
	a, b := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	g("worktree", "add", "--detach", a)
	g("worktree", "add", "--detach", b)
	list, e := Worktrees(t.Context(), open(t, d))
	if e != nil {
		t.Fatal(e)
	}
	data, e := os.ReadFile(filepath.Join(b, ".git"))
	if e != nil {
		t.Fatal(e)
	}
	put(t, filepath.Join(a, ".git"), string(data))
	for _, tree := range list.Trees {
		if filepath.Base(tree.Path) == "a" {
			if e := list.Verify(t.Context(), tree); !errors.Is(e, ErrStale) {
				t.Fatal(e)
			}
			return
		}
	}
	t.Fatal("missing worktree")
}

func TestWorktreeRefValidation(t *testing.T) {
	d, g := repo(t)
	r := open(t, d)
	list, e := Worktrees(t.Context(), r)
	if e != nil {
		t.Fatal(e)
	}
	tree := list.Trees[0]
	if e = verifyRefs(t.Context(), r, list.Repository, tree); e != nil {
		t.Fatal("unborn", e)
	}
	if e = list.Verify(t.Context(), tree); e != nil {
		t.Fatal(e)
	}
	g("commit", "--allow-empty", "-qm", "advance")
	if e = verifyRefs(t.Context(), r, list.Repository, tree); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
}
