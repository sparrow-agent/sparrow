package terminal

import (
	"os"
	"testing"

	native "github.com/egoist/mygo/plugins/terminal"
)

// Opt in because LibraryPath may download libghostty-vt.
func TestNativeLogin(t *testing.T) {
	if os.Getenv("SPARROW_TEST_TERMINAL") != "1" {
		t.Skip("set SPARROW_TEST_TERMINAL=1 to run a local login shell")
	}
	shell := os.Getenv("SHELL")
	tab, target, posts := fixture(t)
	t.Setenv("SHELL", shell)
	tab.load = &library
	tab.spawn = func(o native.Options) (process, error) {
		o.Env = []string{"SPARROW_TEST_DIR=" + o.Dir}
		return native.New(o)
	}
	defer tab.Close()
	for _, command := range []string{"test \"$(pwd -P)\" = \"$SPARROW_TEST_DIR\" && git --version && go version && exit 7 || exit 1\r", "exit 7\r"} {
		tab.Start(target)
		receive(t, posts)()
		st := tab.State.Peek()
		if st.Phase != Running {
			t.Fatal(st)
		}
		st.Terminal.Send([]byte(command))
		receive(t, posts)()
		if st = tab.State.Peek(); st.Phase != Exited || st.ExitCode != 7 {
			t.Fatal(st)
		}
	}
}
