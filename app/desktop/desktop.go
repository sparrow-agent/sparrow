// Package desktop owns native windows, menu routing and desktop preferences.
// All host state belongs to the UI thread.
package desktop

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/app/views/settings"
	"github.com/sparrow-agent/sparrow/app/views/shell"
	"github.com/sparrow-agent/sparrow/core/prefs"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

type Options struct {
	Runner       state.AppRunner
	Projects     state.SidebarProjects
	Config       config.Config
	Catalog      *config.Catalog
	Settings     state.SettingsService
	Environment  shellenv.ProbeResult
	Prefs        *prefs.Service
	PrefsWarning string
	Updater      UpdaterBridge
}

type desktop struct {
	opts      Options
	work      *mygo.Window
	commands  shell.Commands
	workItems []*mygo.MenuItem
	editor    *editor
	pending   int
}

// Start restores the saved appearance before the first native frame.
func Start(opts Options) func() {
	d := &desktop{opts: opts}
	unsubscribe := d.bindPreferences()
	off := mygo.App.OnBeforeQuit(d.beforeQuit)
	mygo.App.WhenReady(d.start)
	return func() { off(); unsubscribe() }
}

func (d *desktop) bindPreferences() func() {
	initial := d.opts.Prefs.Get()
	theme.Apply(theme.Mode(initial.ThemeMode), nil)
	revision := initial.Revision
	return d.opts.Prefs.Subscribe(func(p prefs.Snapshot) {
		mygo.App.WhenReady(func() {
			if p.Revision <= revision {
				return
			}
			revision = p.Revision
			mode := theme.Mode(p.ThemeMode)
			theme.Apply(mode, nil)
			d.opts.PrefsWarning = ""
			if e := d.editor; e != nil {
				e.post(func() { e.mode.Set(mode); e.warning.Set("") })
			}
		})
	})
}

func (d *desktop) start() {
	mygo.App.SetMenu(d.menu())
	o := d.opts
	d.work = mygo.NewWindow(mygo.WindowOptions{
		Title: "Sparrow", Width: 1440, Height: 900, MinWidth: 800, MinHeight: 600,
		TitleBarStyle: mygo.TitleBarHiddenInset, TitleBarHeight: 46, StateKey: "sparrow-main",
		Content: ui.View(shell.View(func() *mygo.Window { return d.work }, o.Runner, o.Projects, o.Config, o.Catalog, o.Settings, o.Environment, shell.Options{
			OnReady:      func(cmd shell.Commands) { d.commands = cmd },
			OpenSettings: d.openSettings,
			PendingChanged: func(n int) {
				d.pending = n
				if e := d.editor; e != nil {
					e.post(func() { e.pending.Set(n) })
				}
			},
		})),
	})
	d.work.OnFocus(func() { d.enableWork(true) })
	d.work.OnBlur(func() { d.enableWork(false) })
	d.work.OnClose(func(ev *mygo.CloseEvent) {
		// In 3A-1 there is one workspace. Keep it alive until the editor
		// has accepted quit so its menu and pending actions stay reachable.
		if !ev.Quitting && d.editor != nil {
			ev.PreventDefault()
			mygo.App.Quit()
		}
	})
}

func focus(w *mygo.Window) {
	if w == nil || w.IsDestroyed() {
		return
	}
	if w.IsMinimized() {
		w.Restore()
	}
	w.Show()
	w.Focus()
}

type editor struct {
	win         *mygo.Window
	ctx         *ui.Context
	st          *state.SettingsState
	nav         settings.Navigation
	pending     *ui.Signal[int]
	mode        *ui.Signal[theme.Mode]
	diagnostics *ui.Signal[bool]
	warning     *ui.Signal[string]
}

func (e *editor) post(fn func()) {
	if e.ctx == nil {
		return
	}
	e.ctx.Post(func() {
		if e.win != nil && !e.win.IsDestroyed() {
			fn()
		}
	})
}

func (d *desktop) openSettings(cwd, category string) {
	if e := d.editor; e != nil {
		focus(e.win)
		e.post(func() {
			e.st.RefreshTrust()
			e.nav.Open(cwd, category)
		})
		return
	}
	e := &editor{}
	d.editor = e
	e.win = mygo.NewWindow(mygo.WindowOptions{
		Title: "Sparrow 设置", Width: 920, Height: 680, MinWidth: 580, MinHeight: 480, StateKey: "sparrow-settings",
		Content: ui.View(func() {
			e.ctx = ui.Current()
			e.st = state.NewSettingsState(d.opts.Settings)
			ui.OnCleanup(e.st.Dispose)
			ui.OnCleanup(d.opts.Runner.SubscribeGlobal(func(ev runner.GlobalEvent) {
				if ev.DirectoryTrustChanged {
					e.ctx.Post(e.st.RefreshTrust)
				}
			}))
			e.pending = ui.NewSignal(d.pending)
			e.mode = ui.NewSignal(theme.CurrentMode())
			e.warning = ui.NewSignal(d.opts.PrefsWarning)
			e.diagnostics = ui.NewSignal(false)
			shell.DiagnosticsDialog(e.diagnostics, d.opts.Environment)
			settings.View(e.st, settings.Options{
				OnReady: func(nav settings.Navigation) { e.nav = nav },
				OnBack:  func() { d.closeEditor(e) },
				PickDirectory: func(title string) (string, error) {
					paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: e.win, Title: title, Directory: true, CreateDirectories: true})
					if err != nil || len(paths) == 0 {
						return "", err
					}
					return paths[0], nil
				},
				OnOpenDiagnostics: func() { e.diagnostics.Set(true) },
				PendingCount:      e.pending.Get,
				OnOpenPending:     func() { focus(d.work); invoke(d.commands.OnOpenPending) },
				Mode:              e.mode,
				ApplyTheme:        func(mode theme.Mode) { d.applyTheme(e, mode) },
				Warning:           e.warning,
				Version:           d.opts.Updater.Version(),
			})
			e.ctx.Post(func() {
				if d.editor != e {
					return
				}
				if category != "" {
					e.st.ActiveTab.Set(category)
				}
				e.st.RefreshAll(cwd)
			})
		}),
	})
	e.win.OnFocus(func() {
		d.enableWork(false)
		e.post(func() { e.st.RefreshTrust() })
	})
	e.win.OnClose(func(ev *mygo.CloseEvent) {
		if ev.Quitting {
			return
		}
		ev.PreventDefault()
		e.post(func() { e.nav.Leave(func() { d.closeEditor(e) }) })
	})
	e.win.OnClosed(func() {
		if d.editor == e {
			d.editor = nil
		}
	})
	d.enableWork(false)
}

// Never destroy a window from inside its own reactive update.
func (d *desktop) closeEditor(e *editor) {
	mygo.App.WhenReady(func() {
		if d.editor != e {
			return
		}
		e.win.Destroy()
		focus(d.work)
	})
}

func (d *desktop) beforeQuit(ev *mygo.QuitEvent) {
	e := d.editor
	if ev.SessionEnding || e == nil || e.st == nil {
		return
	}
	st := e.st
	if !st.DefaultsDirty.Peek() && !e.nav.Busy() {
		return
	}
	ev.PreventDefault()
	focus(e.win)
	e.post(func() { e.nav.Leave(mygo.App.Quit) })
}

func (d *desktop) applyTheme(e *editor, mode theme.Mode) {
	if e.st.Saving.Peek() || mode == e.mode.Peek() {
		return
	}
	e.st.Saving.Set(true)
	e.st.ErrorMsg.Set("")
	ctx := e.ctx
	go func() {
		err := d.opts.Prefs.Update(func(p *prefs.Preferences) { p.ThemeMode = string(mode) })
		ctx.Post(func() {
			if d.editor != e {
				return
			}
			e.st.Saving.Set(false)
			if err != nil {
				e.st.ErrorMsg.Set("无法保存主题，已保留原来的外观。请检查配置目录的写入权限。")
			}
		})
	}()
}
