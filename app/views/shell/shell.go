package shell

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/health"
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

// View builds the Stage 0 split-pane AppShell with theme switching and P4
// environment diagnostics. It runs once per window mount.
func View(envRes shellenv.ProbeResult) func() {
	return func() {
		sidebarW := ui.NewSignal[float32](240)
		mode := ui.NewSignal(theme.CurrentMode())
		info := health.Check()

		ui.Split(sidebarW, func() {
			sidebar(info, mode)
		}, func() {
			ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Column().Style(theme.MainPanel).Children(func() {
					ui.Text("Stage 0 — Sparrow AppShell").Style(theme.Title)
					ui.Text("Native GPU UI powered by MyGo v1.0.0-beta.16 (no WebView, no local HTTP port).").Style(theme.Muted)
					EnvDiagnosticsSection(envRes)
				})
			})
		}).Reset(240).Style(theme.Page)
	}
}

func sidebar(info health.Info, mode *ui.Signal[theme.Mode]) {
	ui.Column().Style(theme.Sidebar).Children(func() {
		ui.Text("Sparrow").Style(theme.Title)
		ui.Text("Stage 0 Scaffold").Style(theme.Muted)
		ui.Box().Style(theme.Rule)

		ui.Column().Style(s.Gap(6)).Children(func() {
			ui.Text("SDK Wiring").Style(theme.Subtitle)
			ui.Textf("Session Schema: v%d", info.SessionSchemaVersion).Style(theme.Muted)
			ui.Text("Core MyGo Deps: 0").Style(theme.Muted)
		})

		ui.Box().Style(theme.Rule)

		ui.Column().Style(s.Gap(8)).Children(func() {
			ui.Text("Appearance").Style(theme.Subtitle)
			ui.Text(func() string { return "Current: " + string(mode.Get()) }).Style(theme.Muted)
			ui.Row().Style(s.Gap(6)).Children(func() {
				ui.Button("Light").OnClick(func() { theme.Apply(theme.ModeLight, mode) })
				ui.Button("Dark").OnClick(func() { theme.Apply(theme.ModeDark, mode) })
				ui.Button("System").OnClick(func() { theme.Apply(theme.ModeSystem, mode) })
			})
		})

		ui.Box().Style(s.Grow(1))
		ui.Text("Sessions & projects will land in Stage 1.").Style(theme.Muted)
	})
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
		ui.Textf("Shell: %s  |  Applied: %v", envRes.Shell, envRes.Applied).Style(theme.Body)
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
