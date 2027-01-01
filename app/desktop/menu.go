package desktop

import "github.com/egoist/mygo"

func invoke(fn func()) {
	if fn != nil {
		fn()
	}
}

func (d *desktop) enableWork(enabled bool) {
	for _, item := range d.workItems {
		item.SetEnabled(enabled)
	}
}

func (d *desktop) menu() *mygo.Menu {
	// Resolve commands at click time: the native menu precedes view mounting.
	work := func(label, key string, cmd *func()) *mygo.MenuItem {
		item := &mygo.MenuItem{Label: label, Accelerator: key, Click: func(_ *mygo.MenuItem, w *mygo.Window) {
			if w != nil && w == d.work {
				invoke(*cmd)
			}
		}}
		d.workItems = append(d.workItems, item)
		return item
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu, Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleAbout}, d.opts.Updater.MenuItem(), mygo.Separator(),
			{Label: "设置…", Accelerator: "CmdOrCtrl+,", Click: func(_ *mygo.MenuItem, w *mygo.Window) {
				if d.editor != nil && w == d.editor.win {
					focus(w)
					return
				}
				if d.commands.OnOpenSettings == nil {
					d.openSettings("", "")
				} else {
					invoke(d.commands.OnOpenSettings)
				}
			}},
			mygo.Separator(), {Role: mygo.RoleServices}, mygo.Separator(),
			{Role: mygo.RoleHide}, {Role: mygo.RoleHideOthers}, {Role: mygo.RoleUnhide}, mygo.Separator(), {Role: mygo.RoleQuit},
		}},
		{Label: "文件", Submenu: []*mygo.MenuItem{
			{Label: "新建窗口", Accelerator: "CmdOrCtrl+Shift+N", Click: func(*mygo.MenuItem, *mygo.Window) { d.newWork("") }},
			{Label: "新建会话", Accelerator: "CmdOrCtrl+N", Click: func(_ *mygo.MenuItem, w *mygo.Window) {
				if e := d.editor; e != nil && w == e.win && e.ctx != nil && e.ctx.FocusInOverlay() {
					return
				}
				d.withWork(func(w *workspace) { invoke(w.commands.OnNewSession) })
			}},
			work("搜索会话…", "CmdOrCtrl+K", &d.commands.OnOpenSearch),
			work("导出会话…", "", &d.commands.OnOpenExport),
			mygo.Separator(), {Role: mygo.RoleClose},
		}},
		{Role: mygo.RoleEditMenu},
		{Label: "显示", Submenu: []*mygo.MenuItem{
			work("切换终端", "", &d.commands.OnTerminal),
			work("切换工作区", "", &d.commands.OnFiles),
			work("切换侧栏", "CmdOrCtrl+Alt+S", &d.commands.OnToggleSidebar),
			work("切换会话详情", "", &d.commands.OnToggleInspector),
			mygo.Separator(), {Role: mygo.RoleToggleFullScreen},
		}},
		{Role: mygo.RoleWindowMenu},
		{Label: "帮助", Submenu: []*mygo.MenuItem{
			{Label: "环境诊断…", Click: func(_ *mygo.MenuItem, w *mygo.Window) {
				if e := d.editor; e != nil && w == e.win {
					e.post(func() {
						if !e.ctx.FocusInOverlay() {
							e.diagnostics.Set(true)
						}
					})
				} else if w == d.work {
					invoke(d.commands.OnOpenDiagnostics)
				}
			}},
		}},
	})
}
