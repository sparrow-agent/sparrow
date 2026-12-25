package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
)

type terminalState struct {
	libraryPath func() (string, error)
	newTerminal func(terminal.Options) (*terminal.Terminal, error)
	sessions    sync.WaitGroup

	lookupMu sync.Mutex
	pending  *libraryLookup
}

func newTerminalState() *terminalState {
	return &terminalState{libraryPath: terminal.LibraryPath, newTerminal: terminal.New}
}

type libraryLookup struct {
	done chan struct{}
	path string
	err  error
}

// LibraryPath can spend minutes downloading or waiting on a file lock.
// Share one lookup across tab mounts. Each session can stop waiting without
// canceling the download, and a failed lookup can be retried before New
// calls Load (which caches even its first error).
func (ts *terminalState) lookup() *libraryLookup {
	ts.lookupMu.Lock()
	defer ts.lookupMu.Unlock()
	if ts.pending != nil {
		return ts.pending
	}
	call := &libraryLookup{done: make(chan struct{})}
	ts.pending = call
	go func() {
		call.path, call.err = ts.libraryPath()
		ts.lookupMu.Lock()
		ts.pending = nil
		close(call.done)
		ts.lookupMu.Unlock()
	}()
	return call
}

func (ts *terminalState) start(ctx context.Context, c *ui.Context, dir string, ready func(string, *terminal.Terminal, error)) {
	call := ts.lookup()
	ts.sessions.Go(func() {
		select {
		case <-ctx.Done():
			return
		case <-call.done:
		}
		if ctx.Err() != nil {
			return
		}
		var term *terminal.Terminal
		err := call.err
		if err == nil {
			term, err = ts.newTerminal(terminal.Options{Dir: dir, Command: []string{"/bin/zsh", "-l"}})
		}
		c.Post(func() {
			if ctx.Err() == nil {
				ready(call.path, term, err)
			}
		})
		if err != nil {
			return
		}

		// Own the terminal here even if the window closes before the post runs.
		<-ctx.Done()
		if err := term.Close(); err != nil {
			log.Printf("P3: closing terminal: %v", err)
		}
		select {
		case <-term.Done():
		case <-time.After(3 * time.Second): // MyGo escalates SIGHUP after 2s.
			log.Print("P3: timed out waiting for shell exit")
		}
	})
}

func p3TerminalView(ts *terminalState) {
	c := ui.Current()
	home, _ := os.UserHomeDir()
	cwd := ui.NewSignal(home)
	status := ui.NewSignal("Click \"New Terminal\" to load libghostty-vt and spawn /bin/zsh.")
	libPath := ui.NewSignal("not loaded")
	loading := ui.NewSignal(false)
	current := ui.NewSignal[*terminal.Terminal](nil)

	var cancel context.CancelFunc
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	ui.OnCleanup(stop)

	closeCurrent := func() {
		stop()
		current.Set(nil)
		if loading.Peek() {
			status.Set("Startup canceled. A library download may finish in the background.")
		} else {
			status.Set("Terminal closed. Verify zero orphan/zombie processes with ps command below.")
		}
		loading.Set(false)
	}

	spawn := func() {
		if loading.Peek() {
			return
		}
		stop()
		ctx, cancelStart := context.WithCancel(context.Background())
		cancel = cancelStart
		dir := cwd.Peek()
		current.Set(nil)
		loading.Set(true)
		status.Set("Loading libghostty-vt… The first run may download it from GitHub.")
		ts.start(ctx, c, dir, func(path string, term *terminal.Terminal, err error) {
			loading.Set(false)
			if err != nil {
				stop()
				status.Set(fmt.Sprintf("Terminal startup failed: %v", err))
				return
			}
			libPath.Set(path)
			current.Set(term)
			status.Set(fmt.Sprintf("Shell: /bin/zsh in %q. Test: 中文/Emoji, vim, htop, resize.", dir))
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(14), s.Gap(8)).Children(func() {
		ui.Text("P3 — Embedded Terminal (plugins/terminal + libghostty-vt)").Style(theme.Title)
		ui.Textf("App PID: %d  |  LibraryPath: %s", os.Getpid(), libPath).Selectable().Style(theme.Mono)
		ui.Text("Post-close check: ps -eo pid,ppid,stat,comm | grep -E 'zsh|vim|htop|Z'").Selectable().Style(theme.Mono)
		ui.Text(status).Style(theme.Muted)

		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.TextInput(cwd).Placeholder("Working directory").Label("Terminal cwd").Style(s.Grow(1))
			ui.PrimaryButton("New Terminal").Disabled(loading).OnClick(spawn)
			ui.Button("Close Terminal").Disabled(func() bool { return !loading.Get() && current.Get() == nil }).OnClick(closeCurrent)
		})

		ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Radius(6), s.Overflow(s.Clip)).Children(func() {
			ui.DynamicOn(current.Get, func(term *terminal.Terminal) {
				if term != nil {
					terminal.View(term).Style(s.Width(s.Fill), s.Height(s.Fill)).Focus()
					return
				}
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Text("No active terminal.").Style(theme.Muted)
				})
			})
		})
	})
}
