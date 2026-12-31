package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func put(t *testing.T, root, path, body string) {
	t.Helper()
	p := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func setup(t *testing.T, dir string) *Root {
	t.Helper()
	r, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { r.Close() })
	return r
}
func TestBoundary(t *testing.T) {
	d := t.TempDir()
	put(t, d, "dir/file", "yes")
	put(t, d, ".git/config", "secret")
	outside := t.TempDir()
	put(t, outside, "file", "secret")
	for name, target := range map[string]string{"link": "dir", "outside": outside, "self": "dir/file"} {
		if err := os.Symlink(target, filepath.Join(d, name)); err != nil {
			t.Fatal(err)
		}
	}
	r := setup(t, d)
	for _, p := range []string{"../file", d + "/dir/file", "dir/../dir/file", "a\x00b", ".git/config", ".GIT/config", "link/file", "outside/file", "self", "dir"} {
		if v, e := r.ReadPreview(t.Context(), p); e == nil || v.Text != "" {
			t.Errorf("%q: %+v %v", p, v, e)
		}
	}
	if _, e := r.ReadDir(t.Context(), "link"); e == nil {
		t.Error("listed link")
	}
	if e := os.Rename(d, d+"-old"); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(d + "-old") })
	put(t, d, "dir/file", "new")
	if _, e := r.ReadPreview(t.Context(), "dir/file"); !errors.Is(e, ErrRootChanged) {
		t.Fatal(e)
	}
}
func TestPreview(t *testing.T) {
	d := t.TempDir()
	r := setup(t, d)
	for _, tc := range []struct {
		s   string
		err error
		cut bool
	}{
		{"", nil, false}, {"中文", nil, false}, {"a\x00", ErrBinary, false}, {"\xff", ErrEncoding, false},
		{strings.Repeat("界", 25000), nil, true}, {strings.Repeat("x\n", 20000), nil, false}, {strings.Repeat("x\n", 20001), nil, true},
		{strings.Repeat(strings.Repeat("a", 999)+"\n", 1100), nil, true},
	} {
		put(t, d, "a b", tc.s)
		v, e := r.ReadPreview(t.Context(), "a b")
		if !errors.Is(e, tc.err) || v.Truncated != tc.cut || !utf8.ValidString(v.Text) || len(v.Text) > 1<<20 || v.Lines > 20000 || (!tc.cut && e == nil && v.Text != tc.s) {
			t.Errorf("len %d: %v lines %d cut %t", len(tc.s), e, v.Lines, v.Truncated)
		}
	}
	c, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := r.ReadDir(c, "."); !errors.Is(e, context.Canceled) {
		t.Error(e)
	}
	if _, e := r.ReadPreview(c, "a b"); !errors.Is(e, context.Canceled) {
		t.Error(e)
	}
}
func TestList(t *testing.T) {
	d := t.TempDir()
	put(t, d, ".gitignore", "*.tmp\nignored/\n")
	put(t, d, "src/.gitignore", "!ok.tmp\n")
	put(t, d, "ignored/a", "")
	for _, n := range []string{"src/ok.tmp", "src/x.tmp", "src/vendor/a", "src/tracked.tmp"} {
		put(t, d, n, "")
	}
	r := setup(t, d)
	check := func(dir, want string) {
		t.Helper()
		v, e := r.ReadDir(t.Context(), dir)
		if e != nil {
			t.Fatal(e)
		}
		var names []string
		for _, it := range v.Entries {
			names = append(names, it.Path)
		}
		if strings.Join(names, ",") != want {
			t.Error(names)
		}
	}
	check(".", "src,.gitignore")
	check("src", "src/vendor,src/.gitignore,src/ok.tmp")
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip(e)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-f", "src/tracked.tmp", "ignored/a"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(out))
		}
	}
	put(t, d, "ignored/untracked", "")
	put(t, d, "ignored/.gitignore", "!untracked")
	check("ignored", "ignored/a")
	check(".", "ignored,src,.gitignore")
	check("src", "src/vendor,src/.gitignore,src/ok.tmp,src/tracked.tmp")
}

func TestLocalOnly(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	d := t.TempDir()
	put(t, d, ".gitignore", "src/**/cache\n")
	put(t, d, "src/sub/sub/cache", "")
	put(t, d, "src/sub/sub/keep", "")
	r := setup(t, d)
	v, e := r.ReadDir(t.Context(), "src/sub/sub")
	if e != nil || !v.LocalRulesOnly || len(v.Entries) != 1 || v.Entries[0].Path != "src/sub/sub/keep" {
		t.Fatal(v, e)
	}
}

func TestIdentitySwap(t *testing.T) {
	d := t.TempDir()
	put(t, d, "sub/config", "ok")
	put(t, d, ".git/config", "secret")
	sub := filepath.Join(d, "sub")
	expected, e := os.Stat(sub)
	if e != nil {
		t.Fatal(e)
	}
	resolved, e := filepath.EvalSymlinks(sub)
	if e != nil {
		t.Fatal(e)
	}
	r := setup(t, d)
	f, e := r.open(t.Context(), "sub", true)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if e = os.Rename(sub, sub+"-old"); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(".git", sub); e != nil {
		t.Fatal(e)
	}
	if _, e = openResolved(sub, resolved, expected); !errors.Is(e, ErrRootChanged) {
		t.Fatal(e)
	}
	if _, e = r.list(t.Context(), "sub", f); e == nil {
		t.Error("accepted stale listing")
	}
}
