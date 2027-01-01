package terminal

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	native "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type fakeProcess struct {
	done   chan struct{}
	closed chan struct{}
	code   int
}

func (p *fakeProcess) Done() <-chan struct{} { return p.done }
func (p *fakeProcess) Close() error          { close(p.closed); return nil }
func (p *fakeProcess) ExitCode() int         { return p.code }

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

func fixture(t *testing.T) (*Tab, workspace.TerminalTarget, chan func()) {
	t.Setenv("SHELL", "/bin/sh")
	posts := make(chan func(), 16)
	tab := NewTab(&ui.Context{}, "s")
	tab.post = func(fn func()) { posts <- fn }
	tab.load = &loader{path: func() (string, error) { return "mock", nil }}
	tab.spawn = func(native.Options) (process, error) {
		t.Error("unexpected spawn")
		return nil, errors.New("unexpected spawn")
	}
	dir := t.TempDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	return tab, workspace.TerminalTarget{SessionID: "s", Dir: dir, Confirmed: true, Expected: info}, posts
}

func TestCancelDuringLookup(t *testing.T) {
	tab, target, posts := fixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	tab.load.path = func() (string, error) { close(entered); <-release; return "", nil }
	tab.Start(target)
	receive(t, entered)
	receive(t, tab.Close())
	receive(t, posts)()
	if tab.State.Peek().Phase != Closed {
		t.Fatal(tab.State.Peek())
	}
}

func TestLateSpawnAndCloseWithoutWindow(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS login guard")
	}
	tab, target, posts := fixture(t)
	tab.checkpoint = time.Millisecond
	p := &fakeProcess{make(chan struct{}), make(chan struct{}), 0}
	entered, release := make(chan struct{}), make(chan struct{})
	tab.spawn = func(native.Options) (process, error) { close(entered); <-release; return p, nil }
	if !tab.Start(target) || tab.Start(target) {
		t.Fatal("duplicate start")
	}
	receive(t, entered)
	done := tab.Close()
	if tab.Close() != done {
		t.Fatal("close not idempotent")
	}
	receive(t, posts)()
	if st := tab.State.Peek(); st.Phase != Closing || st.Err == nil {
		t.Fatal(st)
	}
	close(release)
	receive(t, p.closed)
	select {
	case <-done:
		t.Fatal("early release")
	default:
	}
	close(p.done)
	receive(t, done)
	receive(t, posts)()
	if tab.State.Peek().Phase != Closing {
		t.Fatal("late process published")
	}
	receive(t, posts)()
	if tab.State.Peek().Phase != Closed {
		t.Fatal(tab.State.Peek())
	}
}

func TestRetryAndExit(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS login guard")
	}
	tab, target, posts := fixture(t)
	tab.load.path = func() (string, error) { return "", errors.New("offline") }
	tab.Start(target)
	receive(t, posts)()
	if tab.State.Peek().Phase != Failed {
		t.Fatal("lookup failure lost")
	}
	tab.load = &loader{path: func() (string, error) { return "mock", nil }}
	dir, err := filepath.EvalSymlinks(target.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{-1, 7} {
		p := &fakeProcess{make(chan struct{}), make(chan struct{}), code}
		tab.spawn = func(o native.Options) (process, error) {
			if o.Dir != dir || len(o.Command) < 2 || o.Command[len(o.Command)-2] != "/bin/sh" || o.Command[len(o.Command)-1] != "-l" {
				t.Error("invalid login options")
			}
			return p, nil
		}
		tab.Start(target)
		receive(t, posts)()
		if tab.State.Peek().Phase != Running {
			t.Fatal(tab.State.Peek())
		}
		close(p.done)
		receive(t, posts)()
		st := tab.State.Peek()
		if code < 0 && st.Phase != Failed || code >= 0 && (st.Phase != Exited || st.ExitCode != code) {
			t.Fatal(st)
		}
	}
	if err := os.Remove(target.Dir); err != nil {
		t.Fatal(err)
	}
	tab.Start(target)
	receive(t, posts)()
	if tab.State.Peek().Phase != Failed {
		t.Fatal("retry did not revalidate directory")
	}
}

func TestRejectTarget(t *testing.T) {
	tab, target, posts := fixture(t)
	target.SessionID = "other"
	if tab.Start(target) {
		t.Fatal("accepted another session")
	}
	target.SessionID = "s"
	target.Confirmed = false
	tab.Start(target)
	receive(t, posts)()
	if tab.State.Peek().Phase != Failed {
		t.Fatal("unconfirmed directory")
	}
}

func TestViewRetryAndClose(t *testing.T) {
	var tab *Tab
	var retried, closed bool
	tt := ui.NewTester(func() {
		tab = NewTab(ui.Current(), "s")
		tab.View(func() { retried = true }, func() { closed = true })
	}, 360, 200)
	defer tt.Close()
	tt.Frame()
	tab.Start(workspace.TerminalTarget{SessionID: "other"})
	tt.Frame()
	if !tt.HasText("终端启动失败") || tt.Click("重新启动") != nil || !retried {
		t.Fatal(tt.Texts())
	}
	tab.State.Set(State{Phase: Exited, ExitCode: 7})
	tt.Frame()
	if !tt.HasText("Shell 已退出，退出码 7") || tt.Click("关闭终端") != nil || !closed {
		t.Fatal(tt.Texts())
	}
}

func TestDirectorySwapDuringLookup(t *testing.T) {
	for _, mode := range []string{"replace", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			tab, target, posts := fixture(t)
			original := target.Dir
			if mode == "redirect" {
				target.Dir = filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(original, target.Dir); err != nil {
					t.Fatal(err)
				}
			}
			entered, release := make(chan struct{}), make(chan struct{})
			tab.load.path = func() (string, error) { close(entered); <-release; return "", nil }
			tab.Start(target)
			receive(t, entered)
			if mode == "replace" {
				if err := os.Rename(original, filepath.Join(t.TempDir(), "old")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(original, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(target.Dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), target.Dir); err != nil {
					t.Fatal(err)
				}
			}
			close(release)
			receive(t, posts)()
			st := tab.State.Peek()
			if st.Phase != Failed || !errors.Is(st.Err, workspace.ErrRootChanged) {
				t.Fatal(st)
			}
		})
	}
}

func TestDisposeHoldsReservationsThroughCleanup(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS login guard")
	}
	tab, target, posts := fixture(t)
	p := &fakeProcess{make(chan struct{}), make(chan struct{}), 0}
	tab.spawn = func(native.Options) (process, error) { return p, nil }
	if !tab.Start(target) {
		t.Fatal("not started")
	}
	receive(t, posts)()
	done := tab.current.done
	tab.Dispose()
	receive(t, p.closed)
	if stop, err := workspace.ReserveRemoval(); !errors.Is(err, workspace.ErrActiveTerminal) {
		if stop != nil {
			stop()
		}
		t.Fatal("removal during cleanup", err)
	}
	if stop, err := workspace.ReserveSessionDeletion(target.SessionID); !errors.Is(err, workspace.ErrActiveTerminal) {
		if stop != nil {
			stop(false)
		}
		t.Fatal("delete during cleanup", err)
	}
	close(p.done)
	receive(t, done)
	// No window posts have been delivered since disposal.
	stop, err := workspace.ReserveRemoval()
	if err != nil {
		t.Fatal(err)
	}
	stop()
	finish, err := workspace.ReserveSessionDeletion(target.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer finish(false)
	other, _, _ := fixture(t)
	if other.Start(target) || other.Start(target) {
		t.Fatal("started or retried during deletion")
	}
}
