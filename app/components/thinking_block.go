package components

import (
	"fmt"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

// ThinkingBlock renders a collapsible assistant reasoning block whose manual
// expanded state is preserved across streaming deltas and completion.
func ThinkingBlock(row *state.TimelineRow, onToggle func(*state.TimelineRow)) {
	headerText := func() string {
		chars := utf8.RuneCountInString(row.Text.Get())
		if !row.Done.Get() {
			return fmt.Sprintf("思考中…（%d 字）", chars)
		}
		if dur := row.Meta.Get(); dur != "" {
			return fmt.Sprintf("思考过程（%d 字 · %s）", chars, dur)
		}
		return fmt.Sprintf("思考过程（%d 字）", chars)
	}

	ui.Column().Style(theme.ThinkingCard).Children(func() {
		ui.ButtonBase().
			Label(headerText).
			Style(
				s.Direction(s.Horizontal),
				s.Align(s.Center),
				s.Gap(6),
				s.Width(s.Fill),
				s.Cursor(s.CursorPointer),
			).
			OnClick(func() {
				if onToggle != nil {
					onToggle(row)
				}
			}).
			Children(func() {
				ui.Text(func() string {
					if row.Expanded.Get() {
						return "▾"
					}
					return "▸"
				}).Style(theme.Muted)
				ui.Show(func() bool { return !row.Done.Get() }, func() {
					ui.Spinner()
				})
				ui.Text(headerText).Style(theme.Muted, s.NoWrap(true), s.MaxLines(1))
			})

		ui.Show(row.Expanded, func() {
			ui.Column().Style(s.Padding(4, 0, 0, 14), s.Width(s.Fill)).Children(func() {
				ui.Text(row.Text).Selectable().Style(theme.Muted)
			})
		})
	})
}
