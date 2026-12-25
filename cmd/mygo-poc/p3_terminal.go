package main

import (
	"fmt"
	"os"
	"sync"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
)

type terminalState struct {
	mu     sync.Mutex
	active []*terminal.Terminal
}

func newTerminalState() *terminalState {
	return &terminalState{}
}

func (ts *terminalState) track(t *terminal.Terminal) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.active = append(ts.active, t)
}

func (ts *terminalState) closeTerm(t *terminal.Terminal) {
	if t == nil {
		return
	}
	ts.mu.Lock()
	out := ts.active[:0]
	for _, cur := range ts.active {
		if cur != t {
			out = append(out, cur)
		}
	}
	ts.active = out
	ts.mu.Unlock()
	_ = t.Close()
}

func (ts *terminalState) closeAll() {
	ts.mu.Lock()
	list := ts.active
	ts.active = nil
	ts.mu.Unlock()
	for _, t := range list {
		_ = t.Close()
	}
}

func p3TerminalView(ts *terminalState) {
	home, _ := os.UserHomeDir()
	cwd := ui.NewSignal(home)
	status := ui.NewSignal("Click \"New Terminal\" to load libghostty-vt and spawn /bin/zsh.")
	libPath, libErr := terminal.LibraryPath()
	if libErr != nil {
		libPath = fmt.Sprintf("error: %v", libErr)
	}

	var curTerm *terminal.Terminal
	termActive := ui.NewSignal(false)
	termGen := ui.NewSignal(0)

	closeCurrent := func() {
		if curTerm != nil {
			t := curTerm
			curTerm = nil
			termActive.Set(false)
			ts.closeTerm(t)
			status.Set("Terminal closed. Verify zero orphan/zombie processes with ps command below.")
		}
	}

	spawn := func() {
		closeCurrent()
		dir := cwd.Peek()
		t, err := terminal.New(terminal.Options{
			Dir: dir,
		})
		if err != nil {
			status.Set(fmt.Sprintf("terminal.New failed: %v", err))
			return
		}
		curTerm = t
		ts.track(t)
		termActive.Set(false)
		ui.Flush()
		termActive.Set(true)
		termGen.Update(func(n int) int { return n + 1 })
		status.Set(fmt.Sprintf("Spawned shell in %q (generation %d). Test: 中文/Emoji, vim, htop, resize.", dir, termGen.Peek()))
	}

	ui.OnCleanup(closeCurrent)

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(14), s.Gap(8)).Children(func() {
		ui.Text("P3 — Embedded Terminal (plugins/terminal + libghostty-vt)").Style(theme.Title)
		ui.Text(fmt.Sprintf("App PID: %d  |  LibraryPath: %s", os.Getpid(), libPath)).Selectable().Style(theme.Mono)
		ui.Text("Post-close check: ps -eo pid,ppid,stat,comm | grep -E 'zsh|vim|htop|Z'").Selectable().Style(theme.Mono)
		ui.Text(status).Style(theme.Muted)

		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.TextInput(cwd).Placeholder("Working directory").Label("Terminal cwd").Style(s.Grow(1))
			ui.PrimaryButton("New Terminal").OnClick(spawn)
			ui.Button("Close Terminal").Disabled(func() bool { return !termActive.Get() }).OnClick(closeCurrent)
		})

		ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Radius(6), s.Overflow(s.Clip)).Children(func() {
			ui.Show(termActive, func() {
				if curTerm != nil {
					terminal.View(curTerm).Style(s.Width(s.Fill), s.Height(s.Fill)).Focus()
				}
			}, func() {
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Text("No active terminal.").Style(theme.Muted)
				})
			})
		})
	})
}
