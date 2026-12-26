// Package components provides reusable native MyGo widgets for the Sparrow
// chat timeline.
package components

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// MessageActions wires tree navigation, branch editing, and fork callbacks for
// user and assistant message bubbles.
type MessageActions struct {
	IsBusy         func() bool
	OnFork         func(*state.TimelineRow)
	OnEditFrom     func(*state.TimelineRow)
	OnSwitchBranch func(leafID string)
}

func renderOneBranchPoint(bp timeline.BranchPoint, actions MessageActions) {
	if len(bp.Siblings) <= 1 {
		return
	}
	disabled := func() bool {
		return actions.IsBusy != nil && actions.IsBusy()
	}
	ui.Row().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
		ui.Button("‹").
			Label("上一个分支").
			Disabled(func() bool {
				return disabled() || bp.ActiveIndex <= 0
			}).
			OnClick(func() {
				if bp.ActiveIndex <= 0 || actions.OnSwitchBranch == nil {
					return
				}
				actions.OnSwitchBranch(bp.Siblings[bp.ActiveIndex-1].LeafID)
			})
		ui.Text(fmt.Sprintf("%d / %d", bp.ActiveIndex+1, len(bp.Siblings))).Style(theme.Muted)
		ui.Button("›").
			Label("下一个分支").
			Disabled(func() bool {
				return disabled() || bp.ActiveIndex >= len(bp.Siblings)-1
			}).
			OnClick(func() {
				if bp.ActiveIndex >= len(bp.Siblings)-1 || actions.OnSwitchBranch == nil {
					return
				}
				actions.OnSwitchBranch(bp.Siblings[bp.ActiveIndex+1].LeafID)
			})
	})
}

func branchSwitcher(row *state.TimelineRow, actions MessageActions) {
	ui.Show(func() bool {
		return len(row.ExtraBranches.Get()) > 0
	}, func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
			ui.For(row.ExtraBranches, func(bp timeline.BranchPoint) string {
				return bp.ParentEntryID + ":" + fmt.Sprintf("%d/%d", bp.ActiveIndex, len(bp.Siblings))
			}, func(bp timeline.BranchPoint) {
				renderOneBranchPoint(bp, actions)
			})
		})
	})
	ui.Show(func() bool {
		bp := row.Branch.Get()
		return bp != nil && len(bp.Siblings) > 1
	}, func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
			disabled := func() bool {
				return actions.IsBusy != nil && actions.IsBusy()
			}
			ui.Button("‹").
				Label("上一个分支").
				Disabled(func() bool {
					bp := row.Branch.Get()
					return disabled() || bp == nil || bp.ActiveIndex <= 0
				}).
				OnClick(func() {
					bp := row.Branch.Peek()
					if bp == nil || bp.ActiveIndex <= 0 || actions.OnSwitchBranch == nil {
						return
					}
					actions.OnSwitchBranch(bp.Siblings[bp.ActiveIndex-1].LeafID)
				})
			ui.Text(func() string {
				bp := row.Branch.Get()
				if bp == nil {
					return ""
				}
				return fmt.Sprintf("%d / %d", bp.ActiveIndex+1, len(bp.Siblings))
			}).Style(theme.Muted)
			ui.Button("›").
				Label("下一个分支").
				Disabled(func() bool {
					bp := row.Branch.Get()
					return disabled() || bp == nil || bp.ActiveIndex >= len(bp.Siblings)-1
				}).
				OnClick(func() {
					bp := row.Branch.Peek()
					if bp == nil || bp.ActiveIndex >= len(bp.Siblings)-1 || actions.OnSwitchBranch == nil {
						return
					}
					actions.OnSwitchBranch(bp.Siblings[bp.ActiveIndex+1].LeafID)
				})
		})
	})
}

// UserBubble renders a right-aligned user message bubble with optional queue
// badge, asynchronously decoded image thumbnails, and tree actions.
func UserBubble(row *state.TimelineRow, onPreviewImage func(*state.DecodedImage), actions ...MessageActions) {
	var act MessageActions
	if len(actions) > 0 {
		act = actions[0]
	}
	isBusy := func() bool {
		return act.IsBusy != nil && act.IsBusy()
	}
	ui.Column().Style(s.Width(s.Fill), s.Align(s.End), s.Gap(4)).Children(func() {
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

		ui.Show(func() bool {
			return row.EntryID.Get() != "" && (act.OnEditFrom != nil || act.OnFork != nil || row.Branch.Get() != nil)
		}, func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				branchSwitcher(row, act)
				if act.OnEditFrom != nil {
					ui.Button("从此编辑").
						Disabled(isBusy).
						OnClick(func() { act.OnEditFrom(row) })
				}
				if act.OnFork != nil {
					ui.Button("分叉").
						Disabled(isBusy).
						OnClick(func() { act.OnFork(row) })
				}
			})
		})
	})
}

// AssistantMarkdown renders a streaming or completed assistant response with
// model attribution, copy button, branch switcher, and fork action once complete.
func AssistantMarkdown(row *state.TimelineRow, mdOpts *markdown.Options, actions ...MessageActions) {
	var act MessageActions
	if len(actions) > 0 {
		act = actions[0]
	}
	isBusy := func() bool {
		return act.IsBusy != nil && act.IsBusy()
	}
	c := ui.Current()
	ui.Column().Style(theme.AssistantWrap).Children(func() {
		md := markdown.Stream(row.Text, row.Done, mdOpts)
		ui.Show(func() bool {
			return row.Done.Get() && md.Revealed().Get()
		}, func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Padding(2, 0), s.Wrap(true)).Children(func() {
				ui.Show(func() bool { return row.Meta.Get() != "" }, func() {
					ui.Text(row.Meta).Style(theme.Muted)
				})
				branchSwitcher(row, act)
				ui.Button("复制回复").OnClick(func() {
					c.WriteClipboard(row.Text.Peek())
					c.Toast("已复制回复")
				})
				if act.OnFork != nil {
					ui.Show(func() bool { return row.EntryID.Get() != "" }, func() {
						ui.Button("分叉").
							Disabled(isBusy).
							OnClick(func() { act.OnFork(row) })
					})
				}
			})
		})
	})
}
