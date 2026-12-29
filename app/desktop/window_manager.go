package desktop

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/views/shell"
)

type workspace struct {
	afterMount []func(*workspace)
	win        *mygo.Window
	slot       int
	ctx        *ui.Context
	store      *state.AppStore
	commands   shell.Commands
}

func (d *desktop) restore() {
	if d.ending {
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

func (d *desktop) newWork(cwd string) {
	if d.ending {
		return
	}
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
				if cwd != "" {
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
	// Read the latest host snapshot at delivery, not the one captured at mount.
	w.ctx.Post(func() { d.syncWorkStatuses(w) })
	a.Sidebar.OpenWindow = d.newWork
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
			return false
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
