package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

var tabNames = []string{
	"P5 线程",
	"P2 输入法",
	"P1 流式",
	"P3 终端",
	"P4 打包环境",
}

func parseTabFlag(raw string) int {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "p5", "5", "threads":
		return 0
	case "p2", "2", "ime":
		return 1
	case "p1", "1", "stream":
		return 2
	case "p3", "3", "terminal", "term":
		return 3
	case "p4", "4", "env", "package":
		return 4
	default:
		return 0
	}
}

func main() {
	tabFlag := flag.String("tab", "p5", "initial PoC tab: p5|p2|p1|p3|p4")
	flag.Parse()
	initialTab := parseTabFlag(*tabFlag)

	envRes := shellenv.Apply(context.Background(), shellenv.ProbeOptions{})

	mygo.App.WhenReady(func() {
		var closeHook func()
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:  "MyGo PoC Suite — Stage 0 (v1.0.0-beta.16)",
			Width:  1120,
			Height: 780,
			Content: ui.View(func() {
				c := ui.Current()
				tab := ui.NewSignal(initialTab)
				mode := ui.NewSignal(theme.CurrentMode())
				metrics := newMetricsCollector(c)

				termState := newTerminalState()
				closeHook = termState.closeAll

				ui.Column().Style(theme.Page).Children(func() {
					// Top navigation & theme toggle bar
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(8, 16),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Background(s.Palette.Surface),
					).Children(func() {
						ui.Tabs(tab, tabNames...).Label("PoC Gates")
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Text(fmt.Sprintf("Tab: %s", tabNames[initialTab])).Hidden(true)
							ui.Button("Light").OnClick(func() { theme.Apply(theme.ModeLight, mode) })
							ui.Button("Dark").OnClick(func() { theme.Apply(theme.ModeDark, mode) })
						})
					})
					ui.Box().Style(theme.Rule)

					// Active PoC panel
					ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
						ui.TabPanels(tab,
							func() { p5ThreadsView(c) },
							func() { p2IMEView(c) },
							func() { p1StreamView(c, metrics) },
							func() { p3TerminalView(termState) },
							func() { p4EnvView(envRes) },
						)
					})

					ui.Box().Style(theme.Rule)
					// Persistent bottom metrics bar
					metricsBar(metrics)
				})
			}),
		})
		win.OnClosed(func() {
			if closeHook != nil {
				closeHook()
			}
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
