package terminal

import (
	"os"
	"path/filepath"
	"testing"

	native "github.com/egoist/mygo/plugins/terminal"
)

// Run only from the isolated bundle built by scripts/check-terminal-bundle.sh.
func TestBundleLogin(t *testing.T) {
	if os.Getenv("SPARROW_TEST_BUNDLE") != "1" {
		t.Skip("requires a packaged terminal library")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(exe), "..", "Resources", "libghostty-vt.dylib")
	path, err := native.LibraryPath()
	if err != nil || filepath.Clean(path) != want {
		t.Fatalf("LibraryPath = %q, %v; want %q", path, err, want)
	}
	if err := native.Load(); err != nil {
		t.Fatal(err)
	}
	tab, target, posts := fixture(t)
	tab.load = &library
	tab.spawn = func(options native.Options) (process, error) {
		options.Env = []string{"SPARROW_TEST_DIR=" + options.Dir}
		return native.New(options)
	}
	defer tab.Close()
	tab.Start(target)
	receive(t, posts)()
	st := tab.State.Peek()
	if st.Phase != Running {
		t.Fatal(st)
	}
	st.Terminal.Send([]byte("test \"$(pwd -P)\" = \"$SPARROW_TEST_DIR\" && exit 7 || exit 1\r"))
	receive(t, posts)()
	if st = tab.State.Peek(); st.Phase != Exited || st.ExitCode != 7 {
		t.Fatal(st)
	}
	t.Log("loaded Contents/Resources/libghostty-vt.dylib and ran a login shell")
}
