package composer

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/compose"
)

func terminalBlocks(c *state.ComposerState) {
	ui.Show(func() bool { return len(c.TerminalBlocks.Get()) > 0 }, func() {
		ui.Column().Style(s.Width(s.Fill), s.MaxHeight(156), s.Overflow(s.Scroll), s.Gap(4)).Children(func() {
			ui.For(c.TerminalBlocks, func(b *compose.TerminalBlock) *compose.TerminalBlock { return b }, func(b *compose.TerminalBlock) {
				expanded := ui.NewSignal(false)
				label := fmt.Sprintf("%s · 终端输出 %d 字节", b.Source, len(b.Text))
				ui.Column().Style(s.Width(s.Fill), s.Padding(12), s.Background(theme.Colors.SurfaceGroup), s.Radius(theme.RadiusList)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
						ui.Text(label).Style(s.Grow(1), s.MinWidth(0))
						ui.Button(func() string {
							if expanded.Get() {
								return "折叠"
							}
							return "展开"
						}).OnClick(func() { expanded.Set(!expanded.Peek()) })
						ui.Button("移除").Label("移除" + label).OnClick(func() { c.RemoveTerminal(b) })
					})
					ui.Show(expanded, func() { ui.Text(b.Text).Style(theme.Mono, s.BreakAll(true)).Selectable() })
				})
			})
		})
	})
}
