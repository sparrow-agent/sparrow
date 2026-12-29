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
		ui.ButtonBase().
			Label("上一个分支").
			Tooltip("上一个分支").
			Style(theme.IconBtn, s.Width(24), s.Height(24), s.MinWidth(24), s.MinHeight(24)).
			Disabled(func() bool {
				return disabled() || bp.ActiveIndex <= 0
			}).
			OnClick(func() {
				if bp.ActiveIndex <= 0 || actions.OnSwitchBranch == nil {
					return
				}
				actions.OnSwitchBranch(bp.Siblings[bp.ActiveIndex-1].LeafID)
			}).
			Children(func() {
				ui.Text("‹").Style(s.FontSize(14), s.TextColor(theme.Colors.TextMuted))
			})
		ui.Text(fmt.Sprintf("%d / %d", bp.ActiveIndex+1, len(bp.Siblings))).Style(theme.TypeCaption, theme.TabularNums)
		ui.ButtonBase().
			Label("下一个分支").
			Tooltip("下一个分支").
			Style(theme.IconBtn, s.Width(24), s.Height(24), s.MinWidth(24), s.MinHeight(24)).
			Disabled(func() bool {
				return disabled() || bp.ActiveIndex >= len(bp.Siblings)-1
			}).
			OnClick(func() {
				if bp.ActiveIndex >= len(bp.Siblings)-1 || actions.OnSwitchBranch == nil {
					return
				}
				actions.OnSwitchBranch(bp.Siblings[bp.ActiveIndex+1].LeafID)
			}).
			Children(func() {
				ui.Text("›").Style(s.FontSize(14), s.TextColor(theme.Colors.TextMuted))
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
			ui.ButtonBase().
				Label("上一个分支").
				Tooltip("上一个分支").
				Style(theme.IconBtn, s.Width(24), s.Height(24), s.MinWidth(24), s.MinHeight(24)).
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
				}).
				Children(func() {
					ui.Text("‹").Style(s.FontSize(14), s.TextColor(theme.Colors.TextMuted))
				})
			ui.Text(func() string {
				bp := row.Branch.Get()
				if bp == nil {
					return ""
				}
				return fmt.Sprintf("%d / %d", bp.ActiveIndex+1, len(bp.Siblings))
			}).Style(theme.TypeCaption, theme.TabularNums)
			ui.ButtonBase().
				Label("下一个分支").
				Tooltip("下一个分支").
				Style(theme.IconBtn, s.Width(24), s.Height(24), s.MinWidth(24), s.MinHeight(24)).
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
				}).
				Children(func() {
					ui.Text("›").Style(s.FontSize(14), s.TextColor(theme.Colors.TextMuted))
				})
		})
	})
}

// UserBubble renders a right-aligned soft-green user message bubble with
// optional queue badge, asynchronously decoded image thumbnails, and tree actions.
func UserBubble(row *state.TimelineRow, onPreviewImage func(*state.DecodedImage), actions ...MessageActions) {
	var act MessageActions
	if len(actions) > 0 {
		act = actions[0]
	}
	isBusy := func() bool {
		return act.IsBusy != nil && act.IsBusy()
	}
	ui.Column().Group().Style(s.Width(s.Fill), s.Align(s.End), s.Gap(4)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
			ui.Column().Style(theme.UserBubble).Children(func() {
				ui.Show(func() bool {
					m := row.Meta.Get()
					return m == "steer" || m == "follow_up"
				}, func() {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
						ui.Text(func() string {
							if row.Meta.Get() == "steer" {
								return "插队引导"
							}
							return "排队续发"
						}).Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(theme.Colors.MessageOnUser))
					})
				})

				ui.Show(func() bool { return row.Text.Get() != "" }, func() {
					ui.Text(row.Text).Selectable().Style(
						s.FontSize(15),
						s.LineHeight(float32(22)/15),
						s.TextColor(theme.Colors.MessageOnUser),
					)
				})

				ui.Show(func() bool { return len(row.Images.Get()) > 0 }, func() {
					ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
						ui.For(row.Images, func(img *state.DecodedImage) string { return img.ID }, func(img *state.DecodedImage) {
							switch {
							case img.Failed:
								ui.Row().Style(
									s.Width(96), s.Height(96), s.Radius(theme.RadiusList),
									s.BorderWidth(1), s.BorderColor(theme.Colors.BorderSubtle),
									s.Background(theme.Colors.SurfaceCanvas),
									s.Align(s.Center), s.Justify(s.Center), s.Padding(6),
								).Children(func() {
									ui.Text("[图片无法预览]").Style(theme.TypeCaption)
								})
							case !img.Decoded || img.Source == nil:
								ui.Row().Style(
									s.Width(96), s.Height(96), s.Radius(theme.RadiusList),
									s.BorderWidth(1), s.BorderColor(theme.Colors.BorderSubtle),
									s.Background(theme.Colors.SurfaceCanvas),
									s.Align(s.Center), s.Justify(s.Center),
								).Children(func() {
									ui.Spinner()
								})
							default:
								curImg := img
								ui.ButtonBase().
									Label("预览图片").
									Style(s.Radius(theme.RadiusList), s.Overflow(s.Clip), s.Cursor(s.CursorPointer), theme.FocusRingStyle).
									OnClick(func() {
										if onPreviewImage != nil {
											onPreviewImage(curImg)
										}
									}).
									Children(func() {
										ui.Image(func() ui.ImageSource { return curImg.Source }).
											Style(s.Width(96), s.Height(96), s.Radius(theme.RadiusList))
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
			ui.Row().Style(s.Gap(4), s.Align(s.Center), s.MinHeight(26)).Children(func() {
				branchSwitcher(row, act)
				if act.OnEditFrom != nil {
					ui.ButtonBase().
						Label("从此编辑").
						Tooltip("编辑为新分支（保留原分支）").
						Style(theme.BtnGhost, s.MinHeight(24), s.Padding(0, 6), s.FontSize(12)).
						Disabled(isBusy).
						OnClick(func() { act.OnEditFrom(row) }).
						Children(func() {
							ui.Text("从此编辑").Style(s.FontSize(12), s.NoWrap(true))
						})
				}
				if act.OnFork != nil {
					ui.ButtonBase().
						Label("分叉").
						Tooltip("从此处新建会话").
						Style(theme.BtnGhost, s.MinHeight(24), s.Padding(0, 6), s.FontSize(12)).
						Disabled(isBusy).
						OnClick(func() { act.OnFork(row) }).
						Children(func() {
							ui.Text("分叉").Style(s.FontSize(12), s.NoWrap(true))
						})
				}
			})
		})
	})
}

// AssistantMarkdown renders a streaming or completed assistant response directly
// on the reading surface with inline copy feedback, fork icon, branch switcher,
// and muted historical model attribution.
func AssistantMarkdown(row *state.TimelineRow, mdOpts *markdown.Options, actions ...MessageActions) {
	var act MessageActions
	if len(actions) > 0 {
		act = actions[0]
	}
	isBusy := func() bool {
		return act.IsBusy != nil && act.IsBusy()
	}
	ui.Column().Style(theme.AssistantWrap).Children(func() {
		md := markdown.Stream(row.Text, row.Done, mdOpts)
		ui.Show(func() bool {
			return row.Done.Get() && md.Revealed().Get()
		}, func() {
			ui.Row().Style(s.Gap(4), s.Align(s.Center), s.MinHeight(32), s.Padding(2, 0), s.Wrap(true)).Children(func() {
				CopyButton("复制回复", func() string { return row.Text.Peek() })
				if act.OnFork != nil {
					ui.Show(func() bool { return row.EntryID.Get() != "" }, func() {
						ui.ButtonBase().
							Label("分叉").
							Tooltip("从此处新建会话").
							Style(theme.IconBtn, s.Width(28), s.Height(28)).
							Disabled(isBusy).
							OnClick(func() { act.OnFork(row) }).
							Children(func() {
								ui.Icon(theme.IconGitBranch).Style(s.Width(15), s.Height(15))
							})
					})
				}
				branchSwitcher(row, act)
				ui.Show(func() bool { return row.Meta.Get() != "" }, func() {
					ui.Text(row.Meta).Style(theme.TypeCaption, s.Padding(0, 4))
				})
			})
		})
	})
}
