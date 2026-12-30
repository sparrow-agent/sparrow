package desktop

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/resources"
)

type systemState struct {
	deletedAt         map[string]uint64
	tray              *mygo.Tray
	shortcut          string
	shortcutError     string
	notificationError string
	notes             map[string]*notice
	ready             bool
	latestRun         map[string]uint64
	lastApproval      map[runner.ApprovalRef]bool
}

func (d *desktop) startSystem() {
	d.ready = true
	if !mygo.NotificationsSupported() {
		d.notificationError = "此系统不支持桌面通知。待审批仍可在应用内查看。"
	}
	mygo.App.Dock.SetMenu(mygo.NewMenu(d.actions()))
	tray, err := mygo.NewTray(mygo.TrayOptions{ID: "sparrow", Icon: resources.Tray, IconIsTemplate: true, ToolTip: "Sparrow", Menu: d.trayMenu()})
	if err == nil {
		d.tray = tray
		tray.SetAccessibilityLabel("Sparrow")
		tray.OnMenuWillOpen(func() { d.refreshStatuses(); tray.SetMenu(d.trayMenu()) })
	}
	d.updateBadge()
	p := d.opts.Prefs.Get()
	if !d.register(p.GlobalShortcut) {
		d.shortcutError = "快捷键未注册，请检查冲突并重新录制。"
	}
	if mygo.App.WasOpenedAtLogin() && p.CloseToTray && d.tray != nil && d.tray.Visible() {
		// No visible window will prove this login launch. Recovery actions are now live.
		mygo.Updater.ConfirmStart()
		return
	}
	d.restore()
}

func (d *desktop) stopSystem() {
	d.ending = true
	if d.tray != nil {
		d.tray.Destroy()
		d.tray = nil
	}
	if d.shortcut != "" {
		mygo.GlobalShortcut.Unregister(d.shortcut)
		d.shortcut = ""
	}
	for id := range d.notes {
		d.dismiss(id)
	}
	mygo.App.SetBadgeCount(0)
}

func action(label string, fn func()) *mygo.MenuItem {
	return &mygo.MenuItem{Label: label, Click: func(*mygo.MenuItem, *mygo.Window) { fn() }}
}

func (d *desktop) actions() []*mygo.MenuItem {
	return []*mygo.MenuItem{
		action("打开 Sparrow", d.restore),
		action("新建窗口", func() { d.newWork("") }),
		action("设置…", func() {
			if d.editor != nil {
				focus(d.editor.win)
			} else if d.commands.OnOpenSettings != nil {
				d.commands.OnOpenSettings()
			} else {
				d.openSettings("", "")
			}
		}),
	}
}

func (d *desktop) requests() []runner.ApprovalRef {
	if source, ok := d.opts.Runner.(interface{ PendingRequests() []runner.ApprovalRef }); ok {
		return source.PendingRequests()
	}
	return nil
}

func (d *desktop) summary() string {
	active := 0
	for _, s := range d.statuses {
		if s.State == runner.StateRunning || s.State == runner.StateAwaitingApproval {
			active++
		}
	}
	return fmt.Sprintf("Sparrow · 运行 %d · 待审批 %d", active, d.pending)
}

func (d *desktop) updateBadge() {
	if !d.ready || d.ending {
		return
	}
	mygo.App.SetBadgeCount(d.pending)
	if d.tray != nil {
		d.tray.SetToolTip(d.summary())
	}
	pending := d.requests()
	for ref := range d.lastApproval {
		if !slices.Contains(pending, ref) {
			delete(d.lastApproval, ref)
		}
	}
	for id, n := range d.notes {
		if n.ref.ApprovalID != "" && !slices.Contains(pending, n.ref) {
			d.dismiss(id)
		}
	}
}

func (d *desktop) trayMenu() *mygo.Menu {
	items := []*mygo.MenuItem{{Label: d.summary(), Disabled: true}}
	refs := d.requests()
	for i, ref := range refs[:min(5, len(refs))] {
		items = append(items, action(fmt.Sprintf("待审批 %d · 查看请求", i+1), func() { d.locate(ref) }))
	}
	items = append(items, action("查看全部待审批", d.showPending), mygo.Separator())
	items = append(items, d.actions()...)
	items = append(items, d.opts.Updater.MenuItem(), mygo.Separator(), action("退出 Sparrow", mygo.App.Quit))
	return mygo.NewMenu(items)
}

// System entry points must acknowledge a modal guard instead of silently
// dropping the request or replacing the user's unfinished form.
func (d *desktop) showPending() {
	d.withWork(func(w *workspace) {
		if w.ctx.FocusInOverlay() {
			w.ctx.Toast("请先完成或关闭当前弹窗，再查看待审批。")
			return
		}
		w.store.Sidebar.PendingOpen.Set(true)
	})
}

// Queue actions from login startup until the first workspace has mounted.
func (d *desktop) withWork(fn func(*workspace)) {
	d.restore()
	if len(d.windows) == 0 {
		return
	}
	w := d.windows[0]
	if w.ctx == nil {
		w.afterMount = append(w.afterMount, fn)
		return
	}
	w.ctx.Post(func() {
		if !w.win.IsDestroyed() {
			fn(w)
		}
	})
}

func (d *desktop) register(key string) bool {
	if d.shortcut != "" {
		mygo.GlobalShortcut.Unregister(d.shortcut)
		d.shortcut = ""
	}
	if key == "" {
		return true
	}
	err := mygo.GlobalShortcut.RegisterWith(key, mygo.GlobalShortcutOptions{ID: "toggle-window", Description: "显示或隐藏 Sparrow"}, func() {
		if d.ending {
			return
		}
		if d.work != nil && d.work.IsFocused() && d.work.IsVisible() {
			d.work.Hide()
		} else {
			d.restore()
		}
	})
	if err != nil {
		return false
	}
	d.shortcut = key
	return true
}
