package components

import (
	"fmt"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

// ThinkingBlock renders a lightweight collapsible assistant reasoning row
// directly on the reading column whose expanded state persists across updates.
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

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingMaxWidth), s.Gap(6)).Children(func() {
		ui.ButtonBase().
			Label(headerText).
			Style(
				s.Direction(s.Horizontal),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(4, 6),
				s.Radius(theme.RadiusList),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(theme.Colors.SurfaceHover)),
				theme.FocusRingStyle,
			).
			OnClick(func() {
				if onToggle != nil {
					onToggle(row)
				}
			}).
			Children(func() {
				ui.Show(func() bool { return !row.Done.Get() }, func() {
					ui.Spinner()
				})
				ui.Text(headerText).Style(theme.TypeMeta, s.NoWrap(true), s.MaxLines(1))
				ui.Show(row.Expanded.Get, func() {
					ui.Icon(theme.IconChevronDown).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
				}, func() {
					ui.Icon(theme.IconChevronRight).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
				})
			})

		ui.Show(row.Expanded, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Margin(0, 0, 4, 8),
				s.Padding(4, 0, 4, 14),
				s.BorderWidth(0, 0, 0, 2),
				s.BorderColor(theme.Colors.BorderSubtle),
			).Children(func() {
				ui.Text(row.Text).Selectable().Style(theme.TypeMeta)
			})
		})
	})
}
