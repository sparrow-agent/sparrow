package shell

import (
	"fmt"
	"maps"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/terminal"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

// The window owns processes. Splits, tabs and workspace views may remount.
type terminalPanel struct {
	c                     *ui.Context
	app                   *state.AppStore
	groups                *ui.Signal[map[string]*terminalGroup]
	percent               *ui.Signal[float32]
	confirm               *ui.Signal[*shellTab]
	restore, restoreFiles func()
	filesActive           func() bool
	focused               func() bool
	disposed              bool
	toChat                func()
	pending               *ui.Signal[*selection]
}

type terminalGroup struct {
	id                 string
	tabs               *ui.Signal[[]*shellTab]
	selected           *ui.Signal[int]
	visible, maximized *ui.Signal[bool]
	serial             int
	returnInput        bool
	controlsFocused    func() bool
}

type shellTab struct {
	*terminal.Tab
	group     *terminalGroup
	name, dir string
}

func newTerminalPanel(c *ui.Context, a *state.AppStore) *terminalPanel {
	p := &terminalPanel{
		c: c, app: a,
		groups:  ui.NewSignalFunc(map[string]*terminalGroup{}, nil),
		percent: ui.NewSignal[float32](100.0 / 3),
		confirm: ui.NewSignal[*shellTab](nil),
		focused: func() bool { return false },
	}
	p.mountSelection()
	a.ActiveTerminals = p.active
	ui.Dialog(a.Draining, func(el ui.Element) {
		ui.Text("正在结束任务并保存记录…").Style(theme.Title)
		ui.Text("取消后窗口保持打开，已开始关闭的终端和已中止的任务不会恢复。")
		ui.Button("取消").OnClick(func() { a.Draining.Set(false) })
	})
	a.ForgetTerminals = p.forget
	ui.OnCleanup(func() {
		p.disposed = true
		for _, g := range p.groups.Peek() {
			for _, t := range g.tabs.Peek() {
				t.Dispose()
			}
		}
	})
	ui.DialogFor(p.confirm, func(t *shellTab, el ui.Element) {
		el.Style(s.Width(420), s.MaxWidth(s.Percent(96)), s.Gap(12))
		ui.Text("关闭" + t.name + "？").Style(theme.Title)
		ui.Text("此操作会结束该终端的 Shell 和前后台任务，未保存的工作可能丢失。")
		ui.Text(t.dir).Style(theme.Mono, s.BreakAll(true))
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Button("取消").AutoFocus().OnClick(func() { p.confirm.Set(nil) })
			ui.Button("确认关闭").OnClick(func() {
				p.confirm.Set(nil)
				if p.current() == t.group {
					p.close(t)
				}
			})
		})
	})
	return p
}

func (p *terminalPanel) forget(id string) {
	groups := maps.Clone(p.groups.Peek())
	g := groups[id]
	if g == nil {
		return
	}
	if t := p.confirm.Peek(); t != nil && t.group == g {
		p.confirm.Set(nil)
	}
	for _, t := range g.tabs.Peek() {
		t.Dispose()
	}
	delete(groups, id)
	p.groups.Set(groups)
}

func (p *terminalPanel) current() *terminalGroup { return p.groups.Get()[p.app.Chat.SessionID.Get()] }

func (p *terminalPanel) visible() *terminalGroup {
	if p.app.ScheduleVisible != nil && p.app.ScheduleVisible.Get() {
		return nil
	}
	if g := p.current(); g != nil && g.visible.Get() {
		return g
	}
	return nil
}

func (p *terminalPanel) target() (workspace.TerminalTarget, bool) {
	a := p.app.Chat
	id, ok := a.DisplayedSessionID()
	if !ok || id != a.SessionID.Peek() || a.Cwd.Peek() == "" || a.CwdInfo == nil {
		p.c.Toast("请先打开已确认工作目录的会话")
		return workspace.TerminalTarget{}, false
	}
	return workspace.TerminalTarget{SessionID: id, Dir: a.Cwd.Peek(), Confirmed: true, Expected: a.CwdInfo}, true
}

func (p *terminalPanel) button() {
	b := ui.Button("终端").OnClick(p.toggle)
	p.restore = func() { b.Focus() }
}

func (p *terminalPanel) filesButton() {
	b := ui.Button("终端").OnClick(p.toggle)
	p.restoreFiles = func() { b.Focus() }
}

func (p *terminalPanel) toggle() {
	if p.c.FocusInOverlay() || p.disposed || p.app.Draining.Peek() {
		return
	}
	focused, composing := p.app.Composer.InputState()
	if composing {
		return
	}
	if p.visible() != nil {
		p.hide(true)
		return
	}
	if g := p.current(); g != nil {
		g.returnInput = focused
		g.visible.Set(true)
		return
	}
	target, ok := p.target()
	if !ok {
		return
	}
	g := &terminalGroup{
		id:          target.SessionID,
		returnInput: focused,
		tabs:        ui.NewSignalFunc([]*shellTab{}, nil),
		selected:    ui.NewSignal(0),
		visible:     ui.NewSignal(true),
		maximized:   ui.NewSignal(false),
	}
	groups := maps.Clone(p.groups.Peek())
	groups[g.id] = g
	p.groups.Set(groups)
	p.add(g)
}

func (p *terminalPanel) hide(focus bool) {
	if g := p.current(); g != nil && g.visible.Peek() {
		g.visible.Set(false)
		if focus {
			p.returnFocus(g)
		}
	}
}

func (p *terminalPanel) returnFocus(g *terminalGroup) {
	p.c.Post(func() {
		if p.disposed || p.app.Chat.SessionID.Peek() != g.id || p.visible() != nil || p.c.FocusInOverlay() || p.c.FocusTakesText() || p.app.Draining.Peek() || (p.app.ScheduleVisible != nil && p.app.ScheduleVisible.Peek()) {
			return
		}

		if p.filesActive != nil && p.filesActive() && p.restoreFiles != nil {
			p.restoreFiles()
		} else if g.returnInput {
			p.app.Composer.FocusInput()
		} else if p.restore != nil {
			p.restore()
		}
	})
}

func (g *terminalGroup) busy() bool {
	for _, t := range g.tabs.Get() {
		if t.State.Get().Phase == terminal.Starting {
			return true
		}
	}
	return false
}

func (p *terminalPanel) add(g *terminalGroup) {
	if p.app.Draining.Peek() || p.visible() != g || g.busy() {
		return
	}
	target, ok := p.target()
	if !ok || target.SessionID != g.id {
		return
	}
	g.serial++
	t := &shellTab{Tab: terminal.NewTab(p.c, g.id), group: g, name: fmt.Sprintf("终端 %d", g.serial), dir: target.Dir}
	t.OnToggle = p.toggle
	t.OnAdd = func() {
		if term := t.State.Peek().Terminal; term != nil {
			p.offer(t, term.Selection().Text)
		}
	}
	t.Start(target)
	tabs := append(slices.Clone(g.tabs.Peek()), t)
	g.tabs.Set(tabs)
	g.selected.Set(len(tabs) - 1)
}

func (p *terminalPanel) requestClose(t *shellTab) {
	if t.State.Peek().Phase == terminal.Running {
		p.confirm.Set(t)
		return
	}
	p.close(t)
}

func (p *terminalPanel) close(t *shellTab) <-chan struct{} {
	if t.State.Peek().Phase == terminal.Closing {
		return t.Close()
	}
	done := t.Close()
	p.removeAfterClose(t, done)
	return done
}

func (p *terminalPanel) removeAfterClose(t *shellTab, done <-chan struct{}) {
	go func() {
		<-done
		p.c.Post(func() {
			if p.disposed {
				return
			}
			g := t.group
			if p.groups.Peek()[g.id] != g {
				return
			}
			tabs := slices.Clone(g.tabs.Peek())
			i := slices.Index(tabs, t)
			if i < 0 {
				return
			}
			tabs = slices.Delete(tabs, i, i+1)
			if len(tabs) == 0 {
				restore := g.visible.Peek() && g.controlsFocused != nil && g.controlsFocused()
				groups := maps.Clone(p.groups.Peek())
				delete(groups, g.id)
				p.groups.Set(groups)
				if restore {
					p.returnFocus(g)
				}
				return
			}
			sel := g.selected.Peek()
			if i < sel {
				sel--
			}
			g.selected.Set(min(sel, len(tabs)-1))
			g.tabs.Set(tabs)
		})
	}()
}

func (p *terminalPanel) compact() bool {
	size := p.c.Size().Get()
	return size.Height < 550 || size.Width < 720
}

func (p *terminalPanel) full() bool {
	g := p.visible()
	return g != nil && (g.maximized.Get() || p.compact())
}

func (p *terminalPanel) layout(content func()) {
	ui.Box().Style(theme.Page, s.Grow(1), s.MinWidth(0), s.MinHeight(0)).Children(func() {
		ui.Box().Style(theme.Page).Hidden(p.full).Children(func() {
			ui.SplitVerticalPercent(p.percent, content, func() {
				ui.Show(func() bool { return !p.full() && p.visible() != nil }, p.body)
			}).Second().Collapsed(func() bool { return p.visible() == nil || p.full() }).Limits(ui.SplitLimits{FirstMin: 340, SecondMin: 160}).Reset(100.0 / 3).Label("终端高度").Style(theme.Page)
		})
		ui.Show(p.full, func() {
			ui.Column().Style(theme.Page).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Dynamic(func() s.Attr {
					bar := p.c.TitleBar().Get()
					return s.Of(s.Height(max(theme.ToolbarHeight, bar.Height)), s.Padding(0, 8, 0, bar.Left+8))
				})).Children(func() {
					ui.Button("返回").OnClick(func() { p.hide(true) })
					ui.Button(func() string { return fmt.Sprintf("待处理 %d", p.app.Sidebar.PendingCount.Get()) }).OnClick(func() { p.app.Sidebar.PendingOpen.Set(true) })
					ui.Show(func() bool {
						st := p.app.Chat.Status.Get().State
						return st == runner.StateRunning || st == runner.StateAwaitingApproval
					}, func() { ui.Button("中止").OnClick(p.app.Composer.AbortCurrent) })
				})
				p.body()
			})
		})
	})
}

func (t *shellTab) status() string {
	st := t.State.Get()
	switch st.Phase {
	case terminal.Starting:
		return "启动中"
	case terminal.Running:
		return "运行中"
	case terminal.Closing:
		return "关闭中"
	case terminal.Failed:
		return "启动失败"
	case terminal.Exited:
		return fmt.Sprintf("已退出 %d", st.ExitCode)
	}
	return "已关闭"
}

func (p *terminalPanel) body() {
	ui.DynamicOn(p.visible, func(g *terminalGroup) {
		if g == nil {
			return
		}
		controls := ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Background(s.Palette.Background))
		g.controlsFocused = controls.FocusWithin
		controls.Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(4), s.Padding(4), s.Align(s.Center)).Children(func() {
				ui.Row().Style(s.Overflow(s.ScrollX), s.MinWidth(0), s.Grow(1)).Children(func() {
					ui.DynamicOnFunc(g.tabs.Get, func(tabs []*shellTab) {
						labels := make([]string, len(tabs))
						for i, t := range tabs {
							labels[i] = t.name
						}
						strip := ui.Tabs(g.selected, labels...)
						for i, t := range tabs {
							strip.Choice(i).Label(func() string { return t.name + " " + t.dir + " " + t.status() }).Style(s.MinHeight(32))
						}
						ui.Watch(g.selected.Get, func(i, _ int) { strip.Choice(i).ScrollIntoView(ui.ScrollIntoViewOptions{}) })
					}, slices.Equal[[]*shellTab])
				})
				ui.Button("新建").Label("新建终端").Disabled(g.busy).OnClick(func() { p.add(g) })
				ui.Button("关闭").Label("关闭当前终端").OnClick(func() { p.requestClose(g.tabs.Peek()[g.selected.Peek()]) })
				ui.Show(func() bool { return !p.compact() }, func() {
					ui.Button(func() string {
						if g.maximized.Get() {
							return "还原"
						}
						return "最大化"
					}).OnClick(func() { g.maximized.Set(!g.maximized.Peek()) })
				})
				ui.Button("收起").OnClick(func() { p.hide(true) })
			})
			ui.DynamicOn(func() *shellTab { return g.tabs.Get()[g.selected.Get()] }, func(t *shellTab) {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(0, 8)).Children(func() {
					ui.Text(func() string { return t.name + " · " + t.status() + " · " + t.dir }).Style(theme.Mono, s.Grow(1), s.MinWidth(0), s.SingleLine(true)).Selectable()
					ui.Button("添加到对话").Disabled(func() bool {
						return t.State.Get().Phase != terminal.Running || !t.Selected.Get() || p.app.Composer.Submitting.Get()
					}).OnClick(t.OnAdd)
				})
				box := ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0))
				p.focused = box.FocusWithin
				box.Children(func() {
					t.View(func() {
						if target, ok := p.target(); ok && p.visible() == g && !g.busy() && !p.app.Draining.Peek() {
							t.dir = target.Dir
							t.Start(target)
						}
					}, func() { p.requestClose(t) })
				})
			})
		})
	})
}

func (p *terminalPanel) active(id string) []state.ActiveTerminal {
	var out []state.ActiveTerminal
	for _, g := range p.groups.Peek() {
		if id != "" && g.id != id {
			continue
		}
		for _, t := range g.tabs.Peek() {
			if t.Active() {
				out = append(out, state.ActiveTerminal{Name: fmt.Sprintf("%s · %s · %s", t.name, t.dir, g.id), Stop: func() <-chan struct{} { return p.close(t) }})
			}
		}
	}
	return out
}
