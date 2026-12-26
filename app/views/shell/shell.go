// Package shell wires the sidebar, conversation view, composer, and Stage 0
// environment diagnostics modal into the root desktop window view.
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
	settingsview "github.com/sparrow-agent/sparrow/app/views/settings"
	"github.com/sparrow-agent/sparrow/app/views/sidebar"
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

// View builds the split-pane desktop AppShell wiring sidebar, chat stream,
// composer, settings center, and the environment diagnostics modal.
func View(
	getWin func() *mygo.Window,
	mgr state.AppRunner,
	proj state.SidebarProjects,
	appCfg config.Config,
	catalog *config.Catalog,
	settingsSvc state.SettingsService,
	envRes shellenv.ProbeResult,
) func() {
	return viewWithOptions(getWin, mgr, proj, appCfg, catalog, settingsSvc, envRes, sidebar.Options{})
}

func viewWithOptions(
	getWin func() *mygo.Window,
	mgr state.AppRunner,
	proj state.SidebarProjects,
	appCfg config.Config,
	catalog *config.Catalog,
	settingsSvc state.SettingsService,
	envRes shellenv.ProbeResult,
	sidebarOpts sidebar.Options,
) func() {
	return func() {
		c := ui.Current()
		appStore := state.NewAppStoreWithSettings(mgr, proj, appCfg, catalog, settingsSvc)
		appStore.Bind(c)
		ui.OnCleanup(appStore.Dispose)

		sidebarW := ui.NewSignal[float32](280)
		diagOpen := ui.NewSignal(false)

		pickDir := sidebarOpts.PickDirectory
		if pickDir == nil {
			pickDir = func(title string) (string, error) {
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
		}
		sidebarOpts.PickDirectory = pickDir
		sidebarOpts.OnOpenDiagnostics = func() {
			diagOpen.Set(true)
		}
		sidebarOpts.OnOpenSettings = appStore.OpenSettings
		sidebarOpts.SettingsActive = func() bool {
			return appStore.ActivePane.Get() == "settings"
		}

		ui.Dialog(diagOpen, func(panel ui.Element) {
			panel.Style(s.Width(640), s.MaxWidth(760), s.Gap(12))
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

		saveFile := func(opts mygo.SaveDialogOptions) (string, error) {
			if getWin != nil {
				opts.Parent = getWin()
			}
			return mygo.Dialog.Save(opts)
		}

		ui.Split(sidebarW, func() {
			sidebar.View(appStore.Sidebar, getWin, sidebarOpts)
		}, func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
				ui.Show(func() bool { return appStore.ActivePane.Get() != "settings" }, func() {
					chat.ViewWithOptions(appStore.Chat, func() {
						composer.ViewWithOptions(appStore.Composer, appStore.Chat, composer.Options{
							PickDirectory: pickDir,
						})
					}, chat.Options{
						SaveFile:           saveFile,
						KeepAliveOnUnmount: true,
					})
				})
				ui.Show(func() bool { return appStore.ActivePane.Get() == "settings" }, func() {
					settingsview.View(appStore.Settings, settingsview.Options{
						OnBack:        appStore.ShowChat,
						PickDirectory: pickDir,
					})
				})
			})
		}).Limits(ui.SplitLimits{
			FirstMin:  220,
			FirstMax:  480,
			SecondMin: 400,
		}).Reset(280).Style(theme.Page)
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
			ui.Text("Warning: "+envRes.Warning).Style(s.TextColor(s.Palette.Warning), s.FontSize(12))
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
