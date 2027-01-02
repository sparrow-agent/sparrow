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
	"github.com/sparrow-agent/sparrow/core/schedule"

	"github.com/sparrow-agent/sparrow/core/shellenv"
)

type Options struct {
	Schedules    *schedule.Service
	Runner       state.AppRunner
	Projects     state.SidebarProjects
	Config       config.Config
	Catalog      *config.Catalog
	Settings     state.SettingsService
	Environment  shellenv.ProbeResult
	Prefs        *prefs.Service
	PrefsWarning string
	Updater      UpdaterBridge
	Logs         LogInfo
}

type desktop struct {
	stopSchedules func()
	systemState
	windows    []*workspace // most recently focused first
	confirming bool
	draining   bool
	resumeQuit *quitConsent
	ending     bool

	opts      Options
	work      *mygo.Window
	commands  shell.Commands
	workItems []*mygo.MenuItem
	editor    *editor
	pending   int
	statuses  map[string]runner.SessionStatus
}

// Start restores the saved appearance before the first native frame.
func Start(opts Options) func() {
	d := &desktop{opts: opts}
	if r, ok := opts.Runner.(reminderController); ok {
		r.SetReminderGuard(d.allowReminder)
	}
	unsubscribe := d.bindPreferences()
	offRecovery := watchRecovery(opts.Updater.Version().Version)
	offStatus := d.observeStatuses()
	off := mygo.App.OnBeforeQuit(d.beforeQuit)
	mygo.App.WhenReady(d.start)
	activate := mygo.App.OnActivate(func(visible bool) {
		if !visible || d.work == nil || !d.work.IsVisible() {
			mygo.App.WhenReady(d.restore)
		}
	})
	second := mygo.App.OnSecondInstance(func([]string, string) { mygo.App.WhenReady(d.restore) })
	closed := mygo.App.OnWindowAllClosed(func() {})
	notification := mygo.App.OnNotificationClick(func(id string) { mygo.App.WhenReady(func() { d.notificationClick(id) }) })
	willQuit := mygo.App.OnWillQuit(func(*mygo.QuitEvent) { d.stopSystem() })
	return func() {
		if d.stopSchedules != nil {
			d.stopSchedules()
		}
		willQuit()
		offRecovery()
		offStatus()
		notification()
		closed()
		second()
		activate()
		off()
		unsubscribe()
	}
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
				e.post(func() { e.mode.Set(mode); e.resident.Set(p.CloseToTray); e.warning.Set("") })
			}
		})
	})
}

func (d *desktop) start() {
	mygo.App.SetMenu(d.menu())
	d.startSystem()
	d.startSchedules()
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
	controls         *settings.SystemControls
	notificationHint *ui.Signal[string]
	resident         *ui.Signal[bool]
	source           *mygo.Window
	win              *mygo.Window
	ctx              *ui.Context
	st               *state.SettingsState
	nav              settings.Navigation
	pending          *ui.Signal[int]
	mode             *ui.Signal[theme.Mode]
	diagnostics      *ui.Signal[bool]
	warning          *ui.Signal[string]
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
	e := &editor{source: d.work}
	d.editor = e
	e.win = mygo.NewWindow(mygo.WindowOptions{
		Title: "Sparrow 设置", Width: 920, Height: 680, MinWidth: 580, MinHeight: 480, StateKey: "sparrow-settings",
		Content: ui.View(func() {
			e.ctx = ui.Current()
			e.notificationHint = ui.NewSignal(d.notificationError)
			e.st = state.NewSettingsState(d.opts.Settings)
			ui.OnCleanup(e.st.Dispose)
			ui.OnCleanup(d.opts.Runner.SubscribeGlobal(func(ev runner.GlobalEvent) {
				if ev.DirectoryTrustChanged {
					e.ctx.Post(e.st.RefreshTrust)
				}
			}))
			e.pending = ui.NewSignal(d.pending)
			e.resident = ui.NewSignal(d.opts.Prefs.Get().CloseToTray)
			e.mode = ui.NewSignal(theme.CurrentMode())
			e.warning = ui.NewSignal(d.opts.PrefsWarning)
			e.diagnostics = ui.NewSignal(false)
			shell.DiagnosticsDialog(e.diagnostics, d.opts.Environment)
			e.controls = d.controls(e)
			settings.View(e.st, settings.Options{
				System:  e.controls,
				Updates: d.updateControls(e), LogDirectory: d.opts.Logs.Directory, LogWarning: d.opts.Logs.Warning,
				Resident:    e.resident,
				SetResident: func(value bool) { d.savePreference(e, func(p *prefs.Preferences) { p.CloseToTray = value }) },
				OnReady:     func(nav settings.Navigation) { e.nav = nav },
				OnBack:      func() { d.closeEditor(e) },
				PickDirectory: func(title string) (string, error) {
					paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: e.win, Title: title, Directory: true, CreateDirectories: true})
					if err != nil || len(paths) == 0 {
						return "", err
					}
					return paths[0], nil
				},
				OnOpenDiagnostics: func() { e.diagnostics.Set(true) },
				PendingCount:      e.pending.Get,
				OnOpenPending:     d.showPending,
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
		if e.source != nil && !e.source.IsDestroyed() {
			focus(e.source)
		} else {
			d.restore()
		}
	})
}

func (d *desktop) applyTheme(e *editor, mode theme.Mode) {
	if e.st.Saving.Peek() || mode == e.mode.Peek() {
		return
	}
	d.savePreference(e, func(p *prefs.Preferences) { p.ThemeMode = string(mode) })
}

func (d *desktop) savePreference(e *editor, edit func(*prefs.Preferences)) {
	e.st.Saving.Set(true)
	e.st.ErrorMsg.Set("")
	ctx := e.ctx
	go func() {
		err := d.opts.Prefs.Update(edit)
		ctx.Post(func() {
			if d.editor != e {
				return
			}
			e.st.Saving.Set(false)
			if err != nil {
				p := d.opts.Prefs.Get()
				e.resident.Set(p.CloseToTray)
				e.controls.Notifications.Set(p.NotificationsEnabled)
				e.controls.Approvals.Set(p.NotifyOnApproval)
				e.controls.Failures.Set(p.NotifyOnError)
				e.controls.Completions.Set(p.NotifyOnComplete)
				e.st.ErrorMsg.Set("无法保存桌面偏好，已保留原设置。请检查配置目录的写入权限。")
			}
		})
	}()
}
