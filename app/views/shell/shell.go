// Package shell wires the responsive 3-region desktop AppShell (sidebar,
// centered conversation + composer column, on-demand inspector panel),
// and environment diagnostics modal.
package shell

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/app/views/chat"
	"github.com/sparrow-agent/sparrow/app/views/composer"
	"github.com/sparrow-agent/sparrow/app/views/inspector"
	"github.com/sparrow-agent/sparrow/app/views/sidebar"
	"github.com/sparrow-agent/sparrow/app/views/tasks"
	"github.com/sparrow-agent/sparrow/app/views/workspace"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

type cmdCheck struct {
	label string
	bin   string
	args  []string
}

var diagCommands = []cmdCheck{
	{label: "git", bin: "git", args: []string{"--version"}},
	{label: "go", bin: "go", args: []string{"version"}},
	{label: "node", bin: "node", args: []string{"-v"}},
}

// Commands exposes UI-thread-safe shell actions to the native application menu.
type Commands struct {
	OnTerminal        func()
	OnFiles           func()
	OnNewSession      func()
	OnOpenSearch      func()
	OnOpenExport      func()
	OnOpenSettings    func()
	OnOpenDiagnostics func()
	OnToggleSidebar   func()
	OnToggleInspector func()
}

// Options connects each workspace to the desktop host.
type Options struct {
	Configure    func(*state.AppStore, *ui.Context)
	OnReady      func(Commands)
	OpenSettings func(cwd, category string)
}

// View mounts one workspace. The settings editor lives in its own window.
func View(
	getWin func() *mygo.Window,
	mgr state.AppRunner,
	proj state.SidebarProjects,
	appCfg config.Config,
	catalog *config.Catalog,
	settingsSvc state.SettingsService,
	envRes shellenv.ProbeResult,
	opts Options,
) func() {
	return func() {
		c := ui.Current()
		appStore := state.NewAppStoreWithSettings(mgr, proj, appCfg, catalog, settingsSvc)
		if opts.Configure != nil {
			opts.Configure(appStore, c)
		}
		appStore.Bind(c)
		var sidebarOpts sidebar.Options
		jobs := tasks.New(appStore, func(title string) (string, error) { return sidebarOpts.PickDirectory(title) })
		ui.Watch(appStore.Chat.SessionID.Get, func(_, _ string) { jobs.Active.Set(false) })
		ui.OnCleanup(appStore.Dispose)

		winSize := c.Size()
		sidebarW := ui.NewSignal[float32](theme.SidebarDefaultW)
		sidebarPrefOpen := ui.NewSignal(true)
		inspectorPrefOpen := ui.NewSignal(false)
		overlayPanel := ui.NewSignal("") // "" | "sidebar" | "inspector"
		diagOpen := ui.NewSignal(false)
		treeOpen := ui.NewSignal(false)
		exportOpen := ui.NewSignal(false)

		effectiveWinW := func() float32 {
			w := winSize.Get().Width
			if w <= 0 {
				return 1440
			}
			return w
		}
		clampedSidebarW := func() float32 {
			return max(theme.SidebarMinW, min(theme.SidebarMaxW, sidebarW.Get()))
		}
		sidebarDocked := func() bool {
			return sidebarPrefOpen.Get() && (effectiveWinW()-clampedSidebarW() >= theme.MidMinDockedW)
		}
		effectiveS := func() float32 {
			if sidebarDocked() {
				return clampedSidebarW()
			}
			return 0
		}
		panel := newTerminalPanel(c, appStore)
		files := state.NewFiles()
		panel.filesActive = files.Active.Peek
		ui.OnCleanup(files.Dispose)
		ui.Watch(c.WindowHidden().Get, func(v, _ bool) { files.Review.Hide(v) })
		files.Review.WatchActivation(c)
		ui.Watch(func() bool {
			st := appStore.Chat.Status.Get().State
			return st == runner.StateRunning || st == runner.StateAwaitingApproval
		}, func(v, prev bool) {
			if prev && !v {
				files.Review.Refresh()
			}
		})

		target := func() state.FileTarget {
			id := appStore.Chat.SessionID.Get()
			dir := appStore.Chat.Cwd.Get()
			if id == "" {
				return state.FileTarget{Tree: appStore.Composer.DraftTree, Dir: appStore.Composer.DraftCwd.Get(), Draft: appStore.Composer.CaptureDraftEpoch()}
			}
			return state.FileTarget{Session: id, Dir: dir}
		}
		narrow := func() bool { return effectiveWinW()-effectiveS() < 840 }
		var restore, returnCard func()
		var origin *state.TimelineRow
		panel.toChat = func() { origin = nil; returnCard = nil; files.Exit() }
		back := func() {
			card := returnCard
			returnCard = nil
			origin = nil
			files.Exit()
			c.Post(func() {
				if card != nil {
					card()
					return
				}
				if restore != nil {
					restore()
				}
			})
		}
		ui.Watch(target, func(t, _ state.FileTarget) {
			if files.Active.Peek() && t != files.Target {
				files.Exit()
			}
		})
		ui.Watch(func() uint64 { return uint64(appStore.Chat.ScrollToApproval.Get().Seq) }, func(_, _ uint64) {
			jobs.Active.Set(false)
			panel.hide(false)
			if files.Active.Peek() {
				files.Exit()
			}
		})
		ui.Watch(func() bool {
			active := files.Active.Get()
			items := appStore.Chat.Items.Get()
			if !active || origin == nil {
				return false
			}
			for _, it := range items {
				if it == origin {
					return false
				}
			}
			return true
		}, func(lost, _ bool) {
			if lost {
				files.Exit()
			}
		})
		openReview := func(row *state.TimelineRow, restoreCard func()) {
			tool := row.Tool.Peek()
			id, ok := appStore.Chat.DisplayedSessionID()
			t := target()
			if !ok || id != t.Session || tool.ReviewSession != id || tool.ReviewDir != t.Dir || tool.ReviewPath == "" || files.Active.Peek() {
				return
			}
			for _, it := range appStore.Chat.Items.Peek() {
				if it == row {
					overlayPanel.Set("")
					origin = row
					returnCard = restoreCard
					files.Start(t, true)
					files.Review.Open(tool.ReviewPath)
					return
				}
			}
		}
		openFiles := func() {
			if files.Active.Peek() {
				back()
				return
			}
			t := target()
			if t.Dir == "" {
				c.Toast("请先选择项目目录")
				return
			}
			overlayPanel.Set("")
			returnCard = nil
			origin = nil
			files.Start(t, t.Session != "" || appStore.Composer.DraftExplicit && !appStore.Composer.DraftCwdIsFallback.Peek())
		}
		inspectorAllowed := func() bool {
			return !jobs.Active.Get() && !files.Active.Get() && appStore.Chat.SessionID.Get() != ""
		}
		inspectorDocked := func() bool {
			return inspectorPrefOpen.Get() && inspectorAllowed() && (effectiveWinW()-effectiveS()-theme.InspectorWidth >= theme.MidMinDockedW)
		}

		// Clear stale narrow-window overlay if window widens back to docked mode.
		ui.Watch(effectiveWinW, func(w, _ float32) {
			cur := overlayPanel.Peek()
			sW := max(theme.SidebarMinW, min(theme.SidebarMaxW, sidebarW.Peek()))
			dockS := sidebarPrefOpen.Peek() && (w-sW >= theme.MidMinDockedW)
			effS := float32(0)
			if dockS {
				effS = sW
			}
			if cur == "sidebar" && dockS {
				overlayPanel.Set("")
			}
			if cur == "inspector" && inspectorPrefOpen.Peek() && w-effS-theme.InspectorWidth >= theme.MidMinDockedW {
				overlayPanel.Set("")
			}
		})

		toggleSidebar := func() {
			w := winSize.Peek().Width
			if w <= 0 {
				w = 1440
			}
			sW := max(theme.SidebarMinW, min(theme.SidebarMaxW, sidebarW.Peek()))
			if w-sW >= theme.MidMinDockedW {
				overlayPanel.Set("")
				sidebarPrefOpen.Update(func(v bool) bool { return !v })
				return
			}
			if overlayPanel.Peek() == "sidebar" {
				overlayPanel.Set("")
			} else {
				overlayPanel.Set("sidebar")
			}
		}

		toggleInspector := func() {
			w := winSize.Peek().Width
			if w <= 0 {
				w = 1440
			}
			sW := float32(0)
			if sidebarPrefOpen.Peek() && w-max(theme.SidebarMinW, min(theme.SidebarMaxW, sidebarW.Peek())) >= theme.MidMinDockedW {
				sW = max(theme.SidebarMinW, min(theme.SidebarMaxW, sidebarW.Peek()))
			}
			if w-sW-theme.InspectorWidth >= theme.MidMinDockedW {
				overlayPanel.Set("")
				inspectorPrefOpen.Update(func(v bool) bool { return !v })
				return
			}
			if overlayPanel.Peek() == "inspector" {
				overlayPanel.Set("")
			} else {
				overlayPanel.Set("inspector")
			}
		}

		closeOverlay := func() {
			if overlayPanel.Peek() != "" {
				overlayPanel.Set("")
			}
		}

		openSettings := func(category string) func() {
			return func() {
				closeOverlay()
				cwd := appStore.Chat.Cwd.Peek()
				if cwd == "" {
					cwd = appStore.Composer.DraftCwd.Peek()
				}
				if opts.OpenSettings != nil {
					opts.OpenSettings(cwd, category)
				}
			}
		}
		newSession := func() { jobs.Active.Set(false); closeOverlay(); files.Exit(); appStore.StartNewDraft() }
		search := func() { closeOverlay(); appStore.Sidebar.SearchOpen.Update(func(v bool) bool { return !v }) }
		settings := openSettings("")
		terminal := func() {
			if c.FocusInOverlay() || appStore.Draining.Peek() {
				return
			}
			if jobs.Active.Peek() {
				if jobs.Composing() {
					return
				}
				if panel.current() == nil {
					if _, ok := panel.target(); !ok {
						return
					}
				}
				jobs.Active.Set(false)
				if panel.visible() != nil {
					return
				}
			}
			panel.toggle()
		}
		ui.Shortcut(ui.Ctrl, ui.KeyBackquote, terminal)
		ui.Shortcut(ui.Cmd, ui.KeyN, newSession)
		ui.Shortcut(ui.Cmd, ui.KeyK, search)
		ui.Shortcut(ui.Cmd, ui.KeyComma, settings)
		ui.Shortcut(ui.Cmd|ui.Alt, ui.KeyS, toggleSidebar)
		ui.Shortcut(0, ui.KeyEscape, func() {
			if overlayPanel.Peek() != "" {
				closeOverlay()
			} else if jobs.Active.Peek() && !c.FocusInOverlay() {
				jobs.Active.Set(false)
			} else if files.Active.Peek() && !panel.focused() && !c.FocusInOverlay() {
				if narrow() && files.Review.Visible.Peek() && files.Review.Path.Peek() != "" {
					files.Review.SelectGroup(files.Review.Mode.Peek())
					return
				}
				if narrow() && !files.Review.Visible.Peek() && files.Preview.Peek() != nil {
					files.ReturnToTree()
					return
				}
				back()
			}
		})
		if opts.OnReady != nil {
			command := func(fn func()) func() {
				return func() {
					c.Post(func() {
						if !c.FocusInOverlay() {
							fn()
						}
					})
				}
			}
			opts.OnReady(Commands{
				OnTerminal:     command(terminal),
				OnFiles:        command(func() { jobs.Active.Set(false); openFiles() }),
				OnNewSession:   command(newSession),
				OnOpenSearch:   command(search),
				OnOpenSettings: command(settings),
				OnOpenExport: command(func() {
					if appStore.Chat.SessionID.Peek() != "" && len(appStore.Chat.Items.Peek()) > 0 {
						files.Exit()
						exportOpen.Set(true)
					}
				}),
				OnToggleSidebar: command(toggleSidebar),
				OnToggleInspector: command(func() {
					if appStore.Chat.SessionID.Peek() != "" {
						files.Exit()
						toggleInspector()
					}
				}),
				OnOpenDiagnostics: command(func() { diagOpen.Set(true) }),
			})
		}

		pickDir := func(title string) (string, error) {
			var parent *mygo.Window
			if getWin != nil {
				parent = getWin()
			}
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:            parent,
				Title:             title,
				Directory:         true,
				CreateDirectories: true,
			})
			if err != nil || len(paths) == 0 {
				return "", err
			}
			return paths[0], nil
		}
		sidebarOpts.PickDirectory = pickDir
		sidebarOpts.OnOpenSettings = settings
		sidebarOpts.OnToggleSidebar = toggleSidebar
		if appStore.Schedules != nil {
			sidebarOpts.OnSchedules = func() { closeOverlay(); jobs.Open("") }
		}
		sidebarOpts.OnAfterNavigate = func() {
			jobs.Active.Set(false)
			closeOverlay()
			if files.Active.Peek() {
				files.Exit()
				appStore.Composer.FocusInput()
			}
		}
		sidebarOpts.ExternalDialogs = true

		// Mount global search, pending approvals, delete, and missing-cwd dialogs
		// once at the stable shell root so they stay alive when sidebar is hidden.
		sidebar.RenderGlobalDialogs(appStore.Sidebar, getWin, sidebarOpts)

		DiagnosticsDialog(diagOpen, envRes)

		saveFile := func(opts mygo.SaveDialogOptions) (string, error) {
			if getWin != nil {
				opts.Parent = getWin()
			}
			return mygo.Dialog.Save(opts)
		}

		inspectorOpts := inspector.Options{
			OnClose: func() {
				if overlayPanel.Peek() == "inspector" {
					overlayPanel.Set("")
					return
				}
				inspectorPrefOpen.Set(false)
			},
			OnOpenTree: func() {
				treeOpen.Set(true)
			},
			OnCompact:    appStore.Composer.TriggerCompact,
			OnManageDirs: openSettings(state.SettingsTrust),
		}

		pickImages := func() ([]string, error) {
			var parent *mygo.Window
			if getWin != nil {
				parent = getWin()
			}
			return mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:   parent,
				Title:    "选择图片",
				Multiple: true,
				Filters: []mygo.FileFilter{
					{Name: "Images", Extensions: []string{"png", "jpg", "jpeg", "gif"}},
				},
			})
		}

		mainWorkspace := func() {
			ui.Box().Style(theme.Page).Children(func() {
				ui.Show(jobs.Active, jobs.View)
				ui.Row().Hidden(jobs.Active).Style(s.Width(s.Fill), s.Height(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
					panel.layout(func() {
						ui.Show(files.Active, func() {
							workspace.View(files, appStore, back, toggleSidebar, panel.filesButton, func() bool { return !sidebarDocked() }, narrow)
						})
						ui.Box().Style(theme.Page).Hidden(files.Active).Children(func() {
							chat.ViewWithOptions(appStore.Chat, func() {
								composer.ViewWithOptions(appStore.Composer, appStore.Chat, composer.Options{
									PickDirectory:  pickDir,
									PickImages:     pickImages,
									OnManageModels: openSettings(state.SettingsModels),
									OnManageTrust:  openSettings(state.SettingsTrust),
								})
							}, chat.Options{
								TerminalButton: panel.button, OnReview: openReview, OnFiles: openFiles, RegisterFilesFocus: func(fn func()) { restore = fn },
								SaveFile:           saveFile,
								KeepAliveOnUnmount: true,
								SidebarHidden:      func() bool { return !sidebarDocked() },
								OnToggleSidebar:    toggleSidebar,
								PendingCount:       appStore.Sidebar.PendingCount.Get,
								OnOpenPending:      func() { appStore.Sidebar.PendingOpen.Set(true) },
								InspectorOpen:      func() bool { return inspectorDocked() || overlayPanel.Get() == "inspector" },
								OnToggleInspector:  toggleInspector,
								TreeOpenSignal:     treeOpen,
								ExportOpenSignal:   exportOpen,
								ComposerState:      appStore.Composer,
								PickDirectory:      pickDir,
								OnOpenSettings:     openSettings(state.SettingsModels),
							})
						})

					})
					// Docked right inspector (296pt) when space allows.
					ui.Show(inspectorDocked, func() {
						ui.Box().Style(s.Width(theme.InspectorWidth), s.Height(s.Fill), s.NoShrink(true)).Children(func() {
							inspector.View(appStore.Chat, appStore.Composer, inspectorOpts)
						})
					})
				})
			})
		}

		// Root stack hosts docked split layout plus narrow-window overlays (at most one active).
		ui.Box().Style(theme.Page, s.Position(s.Relative)).Children(func() {
			ui.Show(sidebarDocked, func() {
				ui.Split(sidebarW, func() {
					sidebar.View(appStore.Sidebar, getWin, sidebarOpts)
				}, mainWorkspace).Limits(ui.SplitLimits{
					FirstMin:  theme.SidebarMinW,
					FirstMax:  theme.SidebarMaxW,
					SecondMin: 400,
				}).Reset(theme.SidebarDefaultW).Style(theme.Page)
			}, func() {
				mainWorkspace()
			})

			// Narrow-window overlay backdrop + single drawer panel.
			ui.Show(func() bool { return overlayPanel.Get() != "" }, func() {
				ui.Box().
					Style(
						s.Position(s.Absolute),
						s.Top(0), s.Bottom(0), s.Left(0), s.Right(0),
						s.Background(theme.Colors.OverlayBackdrop),
						s.ZIndex(30),
					).
					OnClick(closeOverlay)
			})
			ui.Show(func() bool { return overlayPanel.Get() == "sidebar" }, func() {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(0), s.Bottom(0), s.Left(0),
					s.Width(theme.SidebarDefaultW),
					s.ZIndex(40),
					theme.OverlayPanelStyle,
				).Children(func() {
					sidebar.View(appStore.Sidebar, getWin, sidebarOpts)
				})
			})
			ui.Show(func() bool { return overlayPanel.Get() == "inspector" && inspectorAllowed() }, func() {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(0), s.Bottom(0), s.Right(0),
					s.Width(theme.InspectorWidth),
					s.ZIndex(40),
					theme.OverlayPanelStyle,
				).Children(func() {
					inspector.View(appStore.Chat, appStore.Composer, inspectorOpts)
				})
			})
		})
	}
}

// EnvDiagnosticsSection renders the login-shell probe diff and interactive
// git/go/node checks used by Stage 0 P4 verification.
func EnvDiagnosticsSection(envRes shellenv.ProbeResult) {
	c := ui.Current()
	status := ui.NewSignal("Click \"Run Tool Checks\" to invoke git, go, and node on a background goroutine.")
	results := ui.NewSignalFunc([]string{}, nil)
	running := ui.NewSignal(false)

	runChecks := func() {
		if running.Peek() {
			return
		}
		running.Set(true)
		status.Set("Running git / go / node checks...")
		results.Set(nil)
		go func() {
			out := make([]string, 0, len(diagCommands))
			for _, dc := range diagCommands {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				cmd := exec.CommandContext(ctx, dc.bin, dc.args...)
				b, err := cmd.CombinedOutput()
				cancel()
				text := strings.TrimSpace(string(b))
				if err != nil {
					out = append(out, fmt.Sprintf("[FAIL] %s %s: %v (%s)", dc.bin, strings.Join(dc.args, " "), err, text))
				} else {
					out = append(out, fmt.Sprintf("[OK]   %s %s -> %s", dc.bin, strings.Join(dc.args, " "), text))
				}
			}
			c.Post(func() {
				results.Set(out)
				status.Set(fmt.Sprintf("Completed %d checks at %s", len(out), time.Now().Format("15:04:05")))
				running.Set(false)
			})
		}()
	}

	ui.Column().Style(theme.Card).Children(func() {
		ui.Text("Login Shell PATH Probe (core/shellenv)").Style(theme.Subtitle)
		ui.Textf("Shell: %s  |  Applied: %v  |  Env vars: %d", envRes.Shell, envRes.Applied, len(envRes.Env)).Style(theme.Body)
		if envRes.Warning != "" {
			ui.Text("Warning: "+envRes.Warning).Style(s.TextColor(theme.Colors.StatusWarning), s.FontSize(12))
		}
		ui.Text("PATH (before probe):").Style(theme.Muted)
		ui.Text(emptyFallback(envRes.PATHBefore)).Selectable().Style(theme.Mono)
		ui.Text("PATH (after probe):").Style(theme.Muted)
		ui.Text(emptyFallback(envRes.PATHAfter)).Selectable().Style(theme.Mono)
	})

	ui.Column().Style(theme.Card).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Width(s.Fill)).Children(func() {
			ui.Text("Runtime Command Diagnostics (P4)").Style(theme.Subtitle)
			ui.PrimaryButton("Run Tool Checks").
				Disabled(running.Get).
				OnClick(runChecks)
		})
		ui.Text(status).Style(theme.Muted)
		ui.For(results, func(line string) string { return line }, func(line string) {
			ui.Text(line).Selectable().Style(theme.Mono)
		})
	})
}

func emptyFallback(v string) string {
	if v == "" {
		return "(empty)"
	}
	return v
}

// DiagnosticsDialog presents diagnostics in the initiating window.
func DiagnosticsDialog(diagOpen *ui.Signal[bool], envRes shellenv.ProbeResult) {
	ui.Dialog(diagOpen, func(panel ui.Element) {
		panel.Style(s.Width(640), s.MaxWidth(s.Percent(96)), s.Gap(12))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("环境诊断").Style(theme.Title)
			ui.Button("关闭").OnClick(func() {
				diagOpen.Set(false)
			})
		})
		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(460)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				EnvDiagnosticsSection(envRes)
			})
		})
	})

}
