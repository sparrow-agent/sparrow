package main

import (
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

func clickP3(t *testing.T, tt *ui.Tester, button string) {
	t.Helper()
	if err := tt.Click(button); err != nil {
		t.Fatal(err)
	}
}

func waitP3(t *testing.T, tt *ui.Tester, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		tt.Frame()
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("P3 timed out: %v", tt.Texts())
}

func TestP3SlowDownloadAllowsCancelAndRetry(t *testing.T) {
	ts := newTerminalState()
	var calls, starts atomic.Int32
	release := make(chan struct{})
	defer close(release)
	ts.libraryPath = func() (string, error) {
		switch calls.Add(1) {
		case 1:
			select {
			case <-release:
				return "canceled", nil
			case <-time.After(3 * time.Second):
				return "", errors.New("UI blocked on library lookup")
			}
		case 2:
			return "", errors.New("download failed")
		}
		return "cached", nil
	}
	ts.newTerminal = func(opts terminal.Options) (*terminal.Terminal, error) {
		starts.Add(1)
		return nil, errors.New("test shell failure")
	}
	tt := ui.NewTester(func() { p3TerminalView(ts) }, 1120, 780)
	defer tt.Close()
	if calls.Load() != 0 {
		t.Fatal("P3 mounted with an eager library lookup")
	}
	shows := func(msg string) bool { return strings.Contains(strings.Join(tt.Texts(), "\n"), msg) }
	clickP3(t, tt, "New Terminal")
	waitP3(t, tt, func() bool { return calls.Load() == 1 && shows("Loading libghostty-vt") })
	clickP3(t, tt, "Close Terminal")
	if !shows("Startup canceled") {
		t.Fatalf("close while loading: %v", tt.Texts())
	}
	// Shutdown must not wait for the still-blocked download.
	ts.sessions.Wait()
	clickP3(t, tt, "New Terminal")
	waitP3(t, tt, func() bool { return shows("download failed") })
	clickP3(t, tt, "New Terminal")
	waitP3(t, tt, func() bool { return shows("test shell failure") })
	ts.sessions.Wait()
	if starts.Load() != 1 {
		t.Fatalf("got %d shell starts, want only the successful lookup", starts.Load())
	}
}

// Opt in with a local library so ordinary unit tests never download native code.
func TestP3ShellLifecycle(t *testing.T) {
	if os.Getenv("MYGO_GHOSTTY_VT") == "" {
		t.Skip("set MYGO_GHOSTTY_VT to the local libghostty-vt to test a real PTY")
	}
	ts := newTerminalState()
	started := make(chan *terminal.Terminal, 1)
	ts.newTerminal = func(opts terminal.Options) (*terminal.Terminal, error) {
		opts.Command = []string{"/bin/zsh", "-f"}
		opts.Dir = os.TempDir()
		term, err := terminal.New(opts)
		if err == nil {
			started <- term
		}
		return term, err
	}
	for _, action := range []string{"close", "switch tab", "close window"} {
		t.Run(action, func(t *testing.T) {
			tab := ui.NewSignal(0)
			tt := ui.NewTester(func() {
				ui.TabPanels(tab, func() { p3TerminalView(ts) }, func() { ui.Text("Other tab") })
			}, 1120, 780)
			t.Cleanup(ts.sessions.Wait)
			t.Cleanup(tt.Close)
			clickP3(t, tt, "New Terminal")
			waitP3(t, tt, func() bool {
				_, empty := tt.Find("No active terminal.")
				return !empty && len(started) > 0
			})
			term := <-started
			tt.Type("echo P3-$((6*7))")
			tt.Key(0, ui.KeyEnter)
			waitP3(t, tt, func() bool { return strings.Contains(term.Text(), "P3-42") })
			cols, rows := term.Size()
			tt.Resize(900, 600)
			waitP3(t, tt, func() bool {
				x, y := term.Size()
				return x < cols && y < rows
			})
			switch action {
			case "close":
				clickP3(t, tt, "Close Terminal")
			case "switch tab":
				tab.Set(1)
				tt.Frame()
			case "close window":
				tt.Close()
			}
			select {
			case <-term.Done():
			case <-time.After(4 * time.Second):
				t.Fatal("shell still running")
			}
		})
	}
}
