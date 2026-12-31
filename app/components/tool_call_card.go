package components

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// ToolCallCard renders a collapsible tool result row matching DESIGN-SYSTEM.md §01 & §04:
// info spinner while running, hand icon while awaiting approval, green check on success,
// red alert on error, inline copy for arguments and full output, and 8 KiB preview cap.
func ToolCallCard(row *state.TimelineRow, onToggle func(*state.TimelineRow), review func(func())) {
	headerLabel := func() string {
		t := row.Tool.Get()
		if t.Summary != "" {
			return fmt.Sprintf("%s %s", t.ToolName, t.Summary)
		}
		return t.ToolName
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.MaxWidth(theme.ReadingMaxWidth),
		s.Padding(10, 14),
		s.Radius(theme.RadiusResult),
		s.Background(theme.Colors.SurfaceGroup),
		s.BorderWidth(1),
		s.BorderColor(theme.Colors.BorderSubtle),
		s.Gap(6),
	).Children(func() {
		ui.ButtonBase().
			Label(headerLabel).
			Style(
				s.Direction(s.Horizontal),
				s.Align(s.Center),
				s.Gap(8),
				s.Width(s.Fill),
				s.MinHeight(28),
				s.Cursor(s.CursorPointer),
				theme.FocusRingStyle,
			).
			OnClick(func() {
				if onToggle != nil {
					onToggle(row)
				}
			}).
			Children(func() {
				ui.DynamicOn(func() timeline.ToolStatus {
					return row.Tool.Get().Status
				}, func(st timeline.ToolStatus) {
					switch st {
					case timeline.ToolRunning:
						ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
							ui.Spinner()
							ui.Text("运行中").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusInfo), s.NoWrap(true))
						})
					case timeline.ToolAwaitingApproval:
						ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
							ui.Icon(theme.IconHand).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.StatusWarning))
							ui.Text("待审批").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusWarning), s.NoWrap(true))
						})
					case timeline.ToolCompleted:
						ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
							ui.Icon(theme.IconCheckCircle).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.StatusSuccess))
							ui.Text("完成").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusSuccess), s.NoWrap(true))
						})
					case timeline.ToolError:
						ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
							ui.Icon(theme.IconAlertCircle).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.StatusDanger))
							ui.Text("错误").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusDanger), s.NoWrap(true))
						})
					}
				})

				ui.Row().Style(
					s.Padding(1, 6),
					s.Radius(6),
					s.Background(theme.Colors.SurfaceSelected),
					s.NoShrink(true),
				).Children(func() {
					ui.Text(func() string { return row.Tool.Get().ToolName }).
						Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(theme.Colors.TextSecondary), s.NoWrap(true))
				})

				ui.Text(func() string { return row.Tool.Get().Summary }).
					Style(theme.TypeMonoSmall, s.SingleLine(true), s.Grow(1), s.MinWidth(0))

				ui.Text(func() string {
					t := row.Tool.Get()
					if t.StartedAt.IsZero() || t.EndedAt.IsZero() {
						return ""
					}
					return state.FormatDuration(t.EndedAt.Sub(t.StartedAt))
				}).Style(theme.TypeCaption, theme.TabularNums, s.NoWrap(true), s.NoShrink(true))

				ui.Show(row.Expanded.Get, func() {
					ui.Icon(theme.IconChevronDown).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
				}, func() {
					ui.Icon(theme.IconChevronRight).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
				})
			})

		if review != nil {
			ui.Show(func() bool { return row.Tool.Get().ReviewPath != "" }, func() {
				btn := ui.Button("查看当前变更")
				btn.OnClick(func() {
					review(func() {
						if btn.Valid() {
							btn.Focus()
						}
					})
				})
			})
			ui.Show(func() bool { return row.Tool.Get().ReviewReason != "" }, func() {
				ui.Text(func() string { return "无法查看变更：" + row.Tool.Get().ReviewReason }).Style(theme.TypeCaption)
			})
		}
		ui.Show(func() bool { return row.Tool.Get().SubagentActivity != "" }, func() {
			ui.Text(func() string {
				t := row.Tool.Get()
				if t.SubagentTokens > 0 {
					return fmt.Sprintf("子代理：%s（%d tokens）", t.SubagentActivity, t.SubagentTokens)
				}
				return "子代理：" + t.SubagentActivity
			}).Style(theme.TypeCaption, s.SingleLine(true))
		})

		ui.Show(row.Expanded, func() {
			ui.Column().Style(s.Gap(10), s.Width(s.Fill), s.Padding(6, 0, 2, 0)).Children(func() {
				SectionDivider()

				ui.Show(func() bool { return row.Tool.Get().Arguments != "" }, func() {
					ui.Column().Style(s.Gap(4), s.Width(s.Fill)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
							ui.Text("入参").Style(theme.TypeCaption)
							CopyButton("复制入参", func() string { return row.Tool.Peek().Arguments })
						})
						ui.Column().Style(
							s.Width(s.Fill), s.Padding(10, 12), s.Radius(theme.RadiusList),
							s.Background(theme.Colors.SurfaceCanvas),
							s.BorderWidth(1), s.BorderColor(theme.Colors.BorderSubtle),
						).Children(func() {
							ui.Text(func() string { return row.Tool.Get().Arguments }).
								Selectable().
								Style(theme.TypeMonoSmall, s.BreakAll(true))
						})
					})
				})

				ui.Show(func() bool { return row.Tool.Get().Output != "" }, func() {
					ui.Column().Style(s.Gap(4), s.Width(s.Fill)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
							ui.Text(func() string {
								if row.Tool.Get().IsError {
									return "错误输出"
								}
								return "输出"
							}).Style(theme.TypeCaption)
							CopyButton("复制完整输出", func() string { return row.Tool.Peek().Output })
						})

						ui.Column().Style(
							s.Width(s.Fill), s.Padding(10, 12), s.Radius(theme.RadiusList),
							s.Background(theme.Colors.SurfaceCanvas),
							s.BorderWidth(1), s.BorderColor(theme.Colors.BorderSubtle),
						).Children(func() {
							ui.Text(func() string {
								out := row.Tool.Get().Output
								if row.ShowFull.Get() {
									return out
								}
								preview, _, _ := state.TruncateOutput(out, state.ToolOutputTruncateBytes)
								return preview
							}).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
						})

						ui.Show(func() bool {
							return len(row.Tool.Get().Output) > state.ToolOutputTruncateBytes
						}, func() {
							ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Show(func() bool { return !row.ShowFull.Get() }, func() {
									ui.Text(func() string {
										_, _, totalKiB := state.TruncateOutput(row.Tool.Get().Output, state.ToolOutputTruncateBytes)
										return fmt.Sprintf("输出已截断（共 %.1f KiB）", totalKiB)
									}).Style(theme.TypeCaption)
								})
								ui.ButtonBase().
									Label(func() string {
										if row.ShowFull.Get() {
											return "收起"
										}
										return "显示全部"
									}).
									Style(theme.BtnGhost, s.MinHeight(26), s.Padding(0, 8)).
									OnClick(func() {
										row.ShowFull.Update(func(v bool) bool { return !v })
									}).
									Children(func() {
										ui.Text(func() string {
											if row.ShowFull.Get() {
												return "收起"
											}
											return "显示全部"
										}).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.NoWrap(true))
									})
							})
						})
					})
				})
			})
		})
	})
}
