package desktop

import (
	"context"
	"fmt"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/views/shell"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
)

type workspace struct {
	closing    bool
	afterMount []func(*workspace)
	win        *mygo.Window
	slot       int
	ctx        *ui.Context
	store      *state.AppStore
	commands   shell.Commands
}

func (d *desktop) restore() {
	if d.ending || d.draining {
		return
	}
	if d.work == nil || d.work.IsDestroyed() {
		d.newWork("")
		return
	}
	focus(d.work)
}

func (d *desktop) selectWork(w *workspace) {
	i := slices.Index(d.windows, w)
	if i < 0 {
		return
	}
	copy(d.windows[1:i+1], d.windows[:i])
	d.windows[0] = w
	d.work, d.commands = w.win, w.commands
}

func (d *desktop) newWork(cwd string) { d.newTarget(cwd, nil) }
func (d *desktop) newTarget(cwd string, tree *state.TreeTarget) {
	if d.ending || d.draining {
		return
	}
	leave, e := ws.Admit()
	if e != nil {
		if len(d.windows) > 0 && d.windows[0].ctx != nil {
			d.windows[0].ctx.Toast(e.Error())
		}
		return
	}
	defer leave()
	w := &workspace{}
	for slices.ContainsFunc(d.windows, func(other *workspace) bool { return other.slot == w.slot }) {
		w.slot++
	}
	key := "sparrow-main"
	if w.slot > 0 {
		key = fmt.Sprintf("sparrow-work-%d", w.slot)
	}
	d.windows = append(d.windows, w)
	o := d.opts
	w.win = mygo.NewWindow(mygo.WindowOptions{
		Title: "Sparrow", Width: 1440, Height: 900, MinWidth: 800, MinHeight: 600,
		TitleBarStyle: mygo.TitleBarHiddenInset, TitleBarHeight: 46, StateKey: key,
		Content: ui.View(shell.View(func() *mygo.Window { return w.win }, o.Runner, o.Projects, o.Config, o.Catalog, o.Settings, o.Environment, shell.Options{
			Configure: func(a *state.AppStore, c *ui.Context) {
				w.ctx, w.store = c, a
				d.configure(w)
				if tree != nil {
					a.Composer.TreePending = true
					epoch := a.Composer.CaptureDraftEpoch()
					go func() {
						consume, err := tree.Handoff(context.Background(), cwd)
						c.Post(func() {
							if w.win.IsDestroyed() || !a.Composer.IsDraftEpoch(epoch) {
								return
							}
							if err != nil {
								c.Toast("无法打开工作树，请重新选择目录。" + err.Error())
								return
							}
							if !consume() {
								c.Toast("工作树已变化，请重新选择目录")
								return
							}
							a.Composer.SetTreeProject(tree)
						})
					}()
				} else if cwd != "" {
					c.Post(func() {
						if !w.win.IsDestroyed() && a.Chat.SessionID.Peek() == "" {
							a.Composer.SetWindowProject(cwd)
						}
					})
				}
			},
			OnReady: func(cmd shell.Commands) {
				w.commands = cmd
				for _, fn := range w.afterMount {
					w.ctx.Post(func() {
						if !w.win.IsDestroyed() {
							fn(w)
						}
					})
				}
				w.afterMount = nil
				if d.work == w.win {
					d.commands = cmd
				}
			},
			OpenSettings: d.openSettings,
		})),
	})
	d.selectWork(w)
	w.win.OnFocus(func() { d.selectWork(w); d.enableWork(true) })
	w.win.OnBlur(func() {
		if d.work == w.win {
			d.enableWork(false)
		}
	})
	w.win.OnClose(func(ev *mygo.CloseEvent) { d.closeWork(w, ev) })
	w.win.OnClosed(func() {
		d.windows = slices.DeleteFunc(d.windows, func(x *workspace) bool { return x == w })
		if d.work == w.win {
			d.work = nil
			d.commands = shell.Commands{}
			if len(d.windows) > 0 {
				d.selectWork(d.windows[0])
			}
		}
	})
	d.enableWork(true)
}

func (d *desktop) owner(id string) *workspace {
	for _, w := range d.windows {
		if w.store != nil && w.store.Chat.OwnsSession(id) {
			return w
		}
	}
	return nil
}

func (d *desktop) configure(w *workspace) {
	a := w.store
	a.Sidebar.HostStatuses = true
	if d.opts.Schedules != nil {
		a.Schedules = d.opts.Schedules
		a.Sidebar.ScheduleUses = d.opts.Schedules.DirectoryUses
	}
	// Read the latest host snapshot at delivery, not the one captured at mount.
	w.ctx.Post(func() { d.syncWorkStatuses(w) })
	a.Sidebar.OpenWindow = d.newWork
	a.Sidebar.WindowUses = func() ([]state.DirectoryUse, error) {
		if tabs := activeTabs(d.windows, ""); len(tabs) > 0 {
			return nil, fmt.Errorf("请先关闭以下终端，Shell 可能已切换目录%s", tabDetail(tabs))
		}
		var uses []state.DirectoryUse
		for _, other := range d.windows {
			if other.store == nil {
				return nil, fmt.Errorf("窗口正在初始化，请稍后重试")
			}
			current, e := other.store.DirectoryUses(other.slot + 1)
			if e != nil {
				return nil, e
			}
			uses = append(uses, current...)
		}
		return uses, nil
	}
	a.Sidebar.OpenTreeWindow = func(t *state.TreeTarget) { d.newTarget(t.Tree.Path, t) }
	a.Chat.RouteTree = func(id string, t *state.TreeTarget) bool {
		target := d.owner(id)
		if target == nil {
			return false
		}
		snap, e := d.opts.Runner.Snapshot(id)
		if e != nil || snap == nil {
			w.ctx.Toast("目标会话正在打开，请稍后重试")
			return true
		}
		if snap.Cwd != t.Tree.Path {
			w.ctx.Toast(fmt.Sprintf("会话实际目录为 %q，请刷新工作树", snap.Cwd))
			return true
		}
		return a.Chat.RouteOpen(id, "")
	}
	a.CanBindCreated = func(id string) bool { return d.owner(id) == nil }
	a.Chat.RouteOpen = func(id, approval string) bool {
		target := d.owner(id)
		if target == nil {
			return false
		}
		if target != w {
			a.Chat.CancelPendingOpen()
			focus(target.win)
		}
		if visible := target.store.ScheduleVisible; visible != nil {
			target.ctx.Post(func() {
				if !target.win.IsDestroyed() {
					visible.Set(false)
				}
			})
		}
		chat := target.store.Chat
		displayed, ok := chat.DisplayedSessionID()
		if ok && displayed == id {
			target.store.Sidebar.NextNavigation()
		}
		if approval != "" {
			chat.RequestScrollToApprovalID(id, approval, !ok || displayed != id)
		}
		return true
	}
	a.Sidebar.RouteDelete = func(summary *session.Summary) bool {
		target := d.owner(summary.ID)
		if target == nil || target == w {
			if a.Sidebar.IsSessionBusyPeek(summary.ID) {
				return false
			}
			tabs := activeTabs(d.windows, summary.ID)
			if len(tabs) == 0 {
				return false
			}
			if !d.confirm(w.win, "关闭终端并删除会话？", "未保存的终端工作会丢失。"+tabDetail(tabs), "关闭并删除") {
				return true
			}
			waitTabs(tabs, func(ok bool) {
				if w.win.IsDestroyed() {
					return
				}
				if !ok {
					w.ctx.Toast("终端仍在清理，会话未删除，请稍后重试")
					return
				}
				a.Sidebar.ConfirmDelete(summary)
			})
			return true
		}
		focus(target.win)
		target.ctx.Post(func() {
			if !target.win.IsDestroyed() {
				target.store.Sidebar.DeleteTarget.Set(summary)
			}
		})
		return true
	}
}
