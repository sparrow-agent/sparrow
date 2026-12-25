// Package components provides reusable native MyGo widgets for the Sparrow
// chat timeline.
package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

// UserBubble renders a right-aligned user message bubble with optional queue
// badge and asynchronously decoded image thumbnails.
func UserBubble(row *state.TimelineRow, onPreviewImage func(*state.DecodedImage)) {
	ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
		ui.Column().Style(theme.UserBubble).Children(func() {
			ui.Show(func() bool {
				m := row.Meta.Get()
				return m == "steer" || m == "follow_up"
			}, func() {
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
					ui.Badge(func() string {
						if row.Meta.Get() == "steer" {
							return "Steer"
						}
						return "Follow-up"
					})
				})
			})

			ui.Show(func() bool { return row.Text.Get() != "" }, func() {
				ui.Text(row.Text).Selectable().Style(theme.Body)
			})

			ui.Show(func() bool { return len(row.Images.Get()) > 0 }, func() {
				ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
					ui.For(row.Images, func(img *state.DecodedImage) string { return img.ID }, func(img *state.DecodedImage) {
						switch {
						case img.Failed:
							ui.Row().Style(
								s.Width(96), s.Height(96), s.Radius(6),
								s.BorderWidth(1), s.BorderColor(s.Palette.Border),
								s.Background(s.Palette.Background),
								s.Align(s.Center), s.Justify(s.Center), s.Padding(6),
							).Children(func() {
								ui.Text("[图片无法预览]").Style(theme.Muted)
							})
						case !img.Decoded || img.Source == nil:
							ui.Row().Style(
								s.Width(96), s.Height(96), s.Radius(6),
								s.BorderWidth(1), s.BorderColor(s.Palette.Border),
								s.Background(s.Palette.Background),
								s.Align(s.Center), s.Justify(s.Center),
							).Children(func() {
								ui.Spinner()
							})
						default:
							curImg := img
							ui.ButtonBase().
								Label("预览图片").
								Style(s.Radius(6), s.Overflow(s.Clip), s.Cursor(s.CursorPointer)).
								OnClick(func() {
									if onPreviewImage != nil {
										onPreviewImage(curImg)
									}
								}).
								Children(func() {
									ui.Image(func() ui.ImageSource { return curImg.Source }).
										Style(s.Width(96), s.Height(96), s.Radius(6))
								})
						}
					})
				})
			})
		})
	})
}

// AssistantMarkdown renders a streaming or completed assistant response with
// model attribution and a one-click copy button once text reveal completes.
func AssistantMarkdown(row *state.TimelineRow, mdOpts *markdown.Options) {
	c := ui.Current()
	ui.Column().Style(theme.AssistantWrap).Children(func() {
		md := markdown.Stream(row.Text, row.Done, mdOpts)
		ui.Show(func() bool {
			return row.Done.Get() && md.Revealed().Get()
		}, func() {
			ui.Row().Style(s.Gap(10), s.Align(s.Center), s.Padding(2, 0)).Children(func() {
				ui.Show(func() bool { return row.Meta.Get() != "" }, func() {
					ui.Text(row.Meta).Style(theme.Muted)
				})
				ui.Button("复制回复").OnClick(func() {
					c.WriteClipboard(row.Text.Peek())
					c.Toast("已复制回复")
				})
			})
		})
	})
}
