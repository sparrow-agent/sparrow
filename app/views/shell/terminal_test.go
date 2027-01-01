package shell

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/terminal"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/schedule"
	"github.com/sparrow-agent/sparrow/core/shellenv"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

func TestTerminalPanel(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	dir := t.TempDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Replace the directory to drive startup failure without a native library.
	if err = os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var a *state.AppStore
	var commands Commands
	rr := stubAppRunner{openSnap: &runner.SessionSnapshot{SessionID: "s1", Title: "Hello Sparrow", Cwd: dir, CwdInfo: info, Status: runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}}}
	tt := ui.NewTester(View(nil, rr, stubProjects{}, config.Config{}, config.NewCatalog(nil), nil, shellenv.ProbeResult{}, Options{Configure: func(app *state.AppStore, _ *ui.Context) { a = app }, OnReady: func(c Commands) { commands = c }}), 1440, 900)
	defer tt.Close()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(label, err, tt.Texts())
		}
		tt.Frame()
	}
	waitShell(t, tt, func() bool { return tt.HasText("Hello Sparrow") }, "row")
	commands.OnTerminal()
	tt.Frame()
	if tt.HasText("收起") {
		t.Fatal("draft terminal")
	}
	click("Hello Sparrow")
	waitShell(t, tt, func() bool { return a.Chat.SessionID.Peek() == "s1" }, "open")
	a.Composer.Draft.Set("keep")
	click("终端")
	failed := func(n string) bool {
		return strings.Contains(strings.Join(tt.Texts(), " "), "终端 "+n+" · 启动失败")
	}
	waitShell(t, tt, func() bool { return failed("1") }, "first")
	click("新建")
	waitShell(t, tt, func() bool { return failed("2") }, "second")
	click("终端 1")
	click("收起")
	tt.Frame()
	if !tt.Focused("终端") {
		t.Error("focus did not return")
	}
	a.Composer.FocusInput()
	tt.Frame()
	tt.Compose("ni", 2)
	tt.Key(0, ui.KeyEnter)
	commands.OnTerminal()
	tt.Frame()
	if tt.HasText("收起") || !tt.Focused("Message composer") {
		t.Fatal("IME interrupted")
	}
	tt.Compose("", 0)
	tt.Key(ui.Ctrl, ui.KeyBackquote)
	tt.Frame()
	click("收起")
	tt.Frame()
	if !tt.Focused("Message composer") {
		t.Fatal("composer focus lost")
	}
	tt.Key(ui.Ctrl, ui.KeyBackquote)
	tt.Frame()
	if !failed("1") {
		t.Fatal(tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if !a.Sidebar.SearchOpen.Peek() {
		t.Fatal("search unavailable")
	}
	commands.OnTerminal()
	tt.Frame()
	if !failed("1") {
		t.Fatal("menu toggled through overlay")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	click("工作区")
	if !failed("1") {
		t.Fatal(tt.Texts())
	}
	click("最大化")
	if !tt.HasText("返回") || !tt.HasText("待处理 0") {
		t.Fatal(tt.Texts())
	}
	click("还原")
	click("返回对话")
	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		for _, z := range []float32{1, 1.25, 1.5} {
			tt.SetZoom(z)
			tt.Resize(800, 600)
			tt.Frame()
			if !tt.HasText("收起") {
				t.Fatal(tt.Texts())
			}
		}
	}
	tt.SetZoom(1)
	tt.Resize(1440, 900)
	tt.Frame()
	for range 3 {
		a.Chat.SessionID.Set("s2")
		tt.Frame()
		if tt.HasText("收起") {
			t.Fatal("leaked panel")
		}
		a.Chat.SessionID.Set("s1")
		tt.Frame()
		if !failed("1") {
			t.Fatal(tt.Texts())
		}
	}
	click("关闭终端")
	waitShell(t, tt, func() bool { return failed("2") }, "selected next")
	click("关闭终端")
	waitShell(t, tt, func() bool { return !tt.HasText("收起") }, "last closed")
	if a.Composer.Draft.Peek() != "keep" {
		t.Fatal("draft lost")
	}
	if len(tt.OwnedWrites()) != 0 || len(tt.Untracked()) != 0 {
		t.Fatal(tt.OwnedWrites(), tt.Untracked())
	}
}

type panelRunner struct {
	stubAppRunner
	sessions map[string]*runner.SessionSnapshot
}

func (r panelRunner) SubscribeSnapshot(id string, _ func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	return r.sessions[id], func() {}, nil
}

func TestNativeTerminalPanel(t *testing.T) {
	if os.Getenv("SPARROW_TEST_TERMINAL") != "1" {
		t.Skip("requires a local login shell and libghostty-vt")
	}
	t.Setenv("SPARROW_HOME", t.TempDir())
	r := panelRunner{sessions: make(map[string]*runner.SessionSnapshot)}
	for _, id := range []string{"first", "second"} {
		dir := t.TempDir()
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		r.sessions[id] = &runner.SessionSnapshot{SessionID: id, Cwd: dir, CwdInfo: info, Status: runner.SessionStatus{SessionID: id, State: runner.StateIdle}}
	}
	var p *terminalPanel
	var searches, leaks int
	tt := ui.NewTester(func() {
		a := state.NewAppStore(r, stubProjects{}, config.NewCatalog(nil))
		a.Bind(ui.Current())
		ui.OnCleanup(a.Dispose)
		p = newTerminalPanel(ui.Current(), a)
		a.ScheduleVisible = ui.NewSignal(false)
		ui.Shortcut(ui.Cmd, ui.KeyK, func() { searches++ })
		ui.Shortcut(ui.Ctrl, ui.KeyC, func() { leaks++ })
		ui.Shortcut(0, ui.KeyEscape, func() { leaks++ })
		ui.Shortcut(0, ui.KeyEnter, func() { leaks++ })
		p.layout(p.button)
	}, 1200, 800)
	defer func() {
		if !p.disposed {
			tt.Close()
		}
	}()
	tt.Frame()
	var processes []<-chan struct{}
	for _, id := range []string{"first", "second"} {
		p.app.Chat.BindExisting(r.sessions[id])
		tt.Frame()
		if err := tt.Click("终端"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		g := p.groups.Peek()[id]
		for i := range 2 {
			if i > 0 {
				if err := tt.Click("新建"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
			}
			tab := g.tabs.Peek()[i]
			waitShell(t, tt, func() bool { return tab.State.Peek().Terminal != nil }, "native terminal")
			term := tab.State.Peek().Terminal
			processes = append(processes, term.Done())
			term.Send([]byte("cd /\r"))
		}
	}
	if !p.focused() {
		t.Fatal("terminal did not take focus")
	}
	// Sending Ctrl+C during login can terminate the shell before its first prompt.
	ready := t.TempDir() + "/ready"
	term := p.current().tabs.Peek()[1].State.Peek().Terminal
	term.Send([]byte(": > '" + strings.ReplaceAll(ready, "'", "'\\''") + "'\r"))
	waitShell(t, tt, func() bool { _, err := os.Stat(ready); return err == nil }, "shell ready")
	tt.Key(ui.Ctrl, ui.KeyC)
	tt.Key(0, ui.KeyEnter)
	tt.Key(0, ui.KeyEscape)
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if searches != 1 || leaks != 0 {
		t.Fatalf("search=%d leaked shell keys=%d", searches, leaks)
	}
	tt.Key(ui.Ctrl, ui.KeyBackquote)
	tt.Frame()
	if p.visible() != nil {
		t.Fatal("terminal did not collapse")
	}
	p.toggle()
	tt.Frame()
	p.app.ScheduleVisible.Set(true)
	tt.Frame()
	if p.visible() != nil {
		t.Fatal("terminal under task page")
	}
	p.app.ScheduleVisible.Set(false)
	tt.Frame()
	if !p.focused() {
		t.Fatal("terminal focus not restored")
	}
	if finish, err := workspace.ReserveSessionDeletion("first"); err == nil {
		finish(false)
		t.Fatal("hidden activity lost")
	}
	if _, err := p.app.DirectoryUses(1); err == nil {
		t.Fatal("unsafe removal allowed")
	}
	for _, id := range []string{"first", "second", "first"} {
		p.app.Chat.BindExisting(r.sessions[id])
		tt.Frame()
		g := p.groups.Peek()[id]
		if g.selected.Peek() != 1 {
			t.Fatal("selection lost")
		}
		tt.SetDark(id == "first")
		tt.Resize(650, 500)
		tt.Frame()
		tt.Resize(1200, 800)
		tt.Frame()
		if err := tt.Click("关闭"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if err := tt.Click("取消"); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
	}
	for _, done := range processes {
		select {
		case <-done:
			t.Fatal("shell exited on remount")
		default:
		}
	}
	tt.Close()
	for _, done := range processes {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("shell leaked")
		}
	}
}

func TestSelectionConfirmation(t *testing.T) {
	var p *terminalPanel
	tt := ui.NewTester(func() {
		a := state.NewAppStore(stubAppRunner{}, stubProjects{}, config.NewCatalog(nil))
		a.Bind(ui.Current())
		ui.OnCleanup(a.Dispose)
		p = newTerminalPanel(ui.Current(), a)
	}, 800, 600)
	defer tt.Close()
	a := p.app
	a.Chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: "s"})
	tt.Frame()
	g := &terminalGroup{id: "s", visible: ui.NewSignal(true), selected: ui.NewSignal(0)}
	tab := &shellTab{Tab: terminal.NewTab(p.c, "s"), group: g, name: "终端 1"}
	g.tabs = ui.NewSignalFunc([]*shellTab{tab}, nil)
	p.groups.Set(map[string]*terminalGroup{"s": g})
	a.Composer.Draft.Set("keep")
	text := strings.Repeat("x", 8192)
	p.offer(tab, text+"中")
	tt.Frame()
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	if len(a.Composer.TerminalBlocks.Peek()) != 0 || p.visible() != g {
		t.Fatal("cancel")
	}
	p.offer(tab, text+"中")
	tt.Frame()
	if err := tt.Click("完整加入"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	blocks := a.Composer.TerminalBlocks.Peek()
	if len(blocks) != 1 || blocks[0].Text != text+"中" || p.visible() != nil || a.Composer.Draft.Peek() != "keep" {
		t.Fatal("append", len(blocks), tt.Texts())
	}
	g.visible.Set(true)
	p.offer(tab, text)
	if len(a.Composer.TerminalBlocks.Peek()) != 2 || p.pending.Peek() != nil {
		t.Fatal("8 KiB boundary")
	}
}

func TestTaskMenuComposition(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	jobs, err := schedule.Open(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	dir := t.TempDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	rr := stubAppRunner{openSnap: &runner.SessionSnapshot{SessionID: "s1", Cwd: dir, CwdInfo: info, Status: runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}}}
	var a *state.AppStore
	var cmd Commands
	tt := ui.NewTester(View(nil, rr, stubProjects{}, config.Config{}, config.NewCatalog(nil), nil, shellenv.ProbeResult{}, Options{Configure: func(app *state.AppStore, _ *ui.Context) { a = app; app.Schedules = jobs }, OnReady: func(c Commands) { cmd = c }}), 1280, 1100)
	defer tt.Close()
	tt.Frame()
	a.Chat.BindExisting(rr.openSnap)
	tt.Frame()
	a.OpenSchedule("")
	tt.Frame()
	if err := tt.Click("新建任务"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, name := range []string{"任务名称", "提示词"} {
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
		tt.Compose("ni", 2)
		cmd.OnTerminal()
		tt.Frame()
		if !a.ScheduleVisible.Peek() || !tt.Focused(name) {
			t.Fatal(name, "composition interrupted")
		}
		tt.Compose("", 0)
	}
}

func TestLateTerminalCloseFocus(t *testing.T) {
	for _, typing := range []bool{false, true} {
		var panel *terminalPanel
		tt := ui.NewTester(func() {
			a := state.NewAppStore(stubAppRunner{}, stubProjects{}, config.NewCatalog(nil))
			a.Bind(ui.Current())
			ui.OnCleanup(a.Dispose)
			panel = newTerminalPanel(ui.Current(), a)
			panel.layout(func() { panel.button(); ui.TextArea(a.Composer.Draft).Label("编辑器") })
		}, 1200, 800)
		tt.Frame()
		g := &terminalGroup{id: panel.app.Chat.SessionID.Peek(), visible: ui.NewSignal(true), maximized: ui.NewSignal(false), selected: ui.NewSignal(0)}
		tab := &shellTab{Tab: terminal.NewTab(panel.c, g.id), group: g, name: "test"}
		tab.State.Set(terminal.State{Phase: terminal.Closing})
		g.tabs = ui.NewSignalFunc([]*shellTab{tab}, nil)
		panel.groups.Set(map[string]*terminalGroup{g.id: g})
		tt.Frame()
		if err := tt.Focus("关闭当前终端"); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		panel.removeAfterClose(tab, done)
		if typing {
			if err := tt.Focus("编辑器"); err != nil {
				t.Fatal(err)
			}
			tt.Compose("ni", 2)
		}
		close(done)
		waitShell(t, tt, func() bool { return panel.current() == nil }, "cleanup")
		tt.Frame()
		if typing && !tt.Focused("编辑器") || !typing && !tt.Focused("终端") {
			t.Fatal("unexpected focus, typing", typing)
		}
		tt.Close()
	}
}
