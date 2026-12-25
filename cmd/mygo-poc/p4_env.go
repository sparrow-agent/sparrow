package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/app/views/shell"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

func p4EnvView(envRes shellenv.ProbeResult) {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(theme.MainPanel).Children(func() {
			ui.Text("P4 — Packaging (ad-hoc .app / .dmg) & Runtime Environment").Style(theme.Title)
			ui.Text("Build with `make build-dmg`, inspect signature/dylibs, then double-click Sparrow.app from Finder (never via `open` from a terminal).").Style(theme.Muted)

			ui.Column().Style(theme.Card).Children(func() {
				ui.Text("Verification Commands").Style(theme.Subtitle)
				ui.Text("make build-dmg").Selectable().Style(theme.Mono)
				ui.Text("codesign -dv --verbose=2 dist/darwin-arm64/Sparrow.app").Selectable().Style(theme.Mono)
				ui.Text("otool -L dist/darwin-arm64/Sparrow.app/Contents/MacOS/Sparrow").Selectable().Style(theme.Mono)
			})

			shell.EnvDiagnosticsSection(envRes)
		})
	})
}
