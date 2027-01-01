package terminal

import (
	"golang.org/x/sys/unix"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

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

func TestNativeSwapBeforePTYStart(t *testing.T) {
	if os.Getenv("SPARROW_TEST_TERMINAL") != "1" {
		t.Skip("requires libghostty-vt")
	}
	tab, target, posts := fixture(t)
	tab.load = &library
	old := t.TempDir() + "/old"
	tab.spawn = func(o native.Options) (process, error) {
		term, err := native.New(o)
		if err != nil {
			return nil, err
		}
		// Without a view MyGo waits 500 ms before starting the PTY.
		if err = os.Rename(target.Dir, old); err == nil {
			err = os.Mkdir(target.Dir, 0700)
		}
		if err != nil {
			term.Close()
			return nil, err
		}
		return term, nil
	}
	defer tab.Close()
	tab.Start(target)
	receive(t, posts)()
	if st := tab.State.Peek(); st.Phase != Running {
		t.Fatal(st)
	}
	receive(t, posts)()
	if st := tab.State.Peek(); st.Phase != Exited || st.ExitCode != 125 {
		t.Fatal(st)
	}
}

func TestCloseForegroundAndBackground(t *testing.T) {
	if os.Getenv("SPARROW_TEST_TERMINAL") != "1" {
		t.Skip("requires libghostty-vt")
	}
	tab, target, posts := fixture(t)
	tab.load = &library
	tab.spawn = func(o native.Options) (process, error) { return native.New(o) }
	tab.Start(target)
	defer tab.Close()
	receive(t, posts)()
	term := tab.State.Peek().Terminal
	if term == nil {
		t.Fatal(tab.State.Peek())
	}
	term.Send([]byte("echo $$ > shell; /bin/sh -c 'trap \"\" HUP TERM; echo $$ > bg; exec /bin/sleep 30' & /bin/sh -c 'trap \"\" HUP TERM; echo $$ > fg; exec /bin/sleep 30'\r"))
	var pids []int
	for _, file := range []string{"shell", "bg", "fg"} {
		deadline := time.Now().Add(4 * time.Second)
		for {
			data, _ := os.ReadFile(target.Dir + "/" + file)
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err == nil && pid > 1 {
				sid, e := unix.Getsid(pid)
				pgid, _ := unix.Getpgid(pid)
				t.Log(file, pid, sid, pgid)
				if e != nil || len(pids) > 0 && sid != pids[0] {
					t.Fatal("unexpected SID", sid, e)
				}
				pids = append(pids, pid)
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(file, term.Text())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	receive(t, tab.Close())
	for _, pid := range pids {
		if unix.Kill(pid, 0) == nil {
			t.Errorf("process %d survived cleanup", pid)
		}
	}
}
