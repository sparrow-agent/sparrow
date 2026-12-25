package components

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// ToolCallCard renders a collapsible tool invocation card with status badge,
// single-line summary, inline subagent progress, JSON argument copy, and
// 8 KiB output truncation.
func ToolCallCard(row *state.TimelineRow, onToggle func(*state.TimelineRow)) {
	c := ui.Current()

	headerLabel := func() string {
		t := row.Tool.Get()
		if t.Summary != "" {
			return fmt.Sprintf("%s %s", t.ToolName, t.Summary)
		}
		return t.ToolName
	}

	ui.Column().Style(theme.ToolCard).Children(func() {
		ui.ButtonBase().
			Label(headerLabel).
			Style(
				s.Direction(s.Horizontal),
				s.Align(s.Center),
				s.Gap(8),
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

				ui.DynamicOn(func() timeline.ToolStatus {
					return row.Tool.Get().Status
				}, func(st timeline.ToolStatus) {
					switch st {
					case timeline.ToolRunning:
						ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
							ui.Spinner()
							ui.Text("运行中").Style(theme.Muted)
						})
					case timeline.ToolAwaitingApproval:
						ui.Badge("待审批").Style(
							s.Background(s.Palette.Surface),
							s.BorderWidth(1),
							s.BorderColor(s.Palette.Warning),
							s.TextColor(s.Palette.Warning),
						)
					case timeline.ToolCompleted:
						ui.Badge("完成").Style(
							s.Background(s.Palette.Surface),
							s.BorderWidth(1),
							s.BorderColor(s.Palette.Success),
							s.TextColor(s.Palette.Success),
						)
					case timeline.ToolError:
						ui.Badge("错误").Style(
							s.Background(s.Palette.Surface),
							s.BorderWidth(1),
							s.BorderColor(s.Palette.Danger),
							s.TextColor(s.Palette.Danger),
						)
					}
				})

				ui.Badge(func() string { return row.Tool.Get().ToolName })

				ui.Text(func() string { return row.Tool.Get().Summary }).
					Style(theme.Body, s.NoWrap(true), s.MaxLines(1), s.Grow(1))

				ui.Text(func() string {
					t := row.Tool.Get()
					if t.StartedAt.IsZero() || t.EndedAt.IsZero() {
						return ""
					}
					return state.FormatDuration(t.EndedAt.Sub(t.StartedAt))
				}).Style(theme.Muted, s.NoWrap(true))
			})

		ui.Show(func() bool { return row.Tool.Get().SubagentActivity != "" }, func() {
			ui.Text(func() string {
				t := row.Tool.Get()
				if t.SubagentTokens > 0 {
					return fmt.Sprintf("子代理：%s（%d tokens）", t.SubagentActivity, t.SubagentTokens)
				}
				return "子代理：" + t.SubagentActivity
			}).Style(theme.Muted, s.NoWrap(true), s.MaxLines(1))
		})

		ui.Show(row.Expanded, func() {
			ui.Column().Style(s.Gap(8), s.Width(s.Fill), s.Padding(4, 0, 0, 0)).Children(func() {
				ui.Show(func() bool { return row.Tool.Get().Arguments != "" }, func() {
					ui.Column().Style(s.Gap(4), s.Width(s.Fill)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
							ui.Text("入参").Style(theme.Muted)
							ui.Button("复制入参").OnClick(func() {
								c.WriteClipboard(row.Tool.Peek().Arguments)
								c.Toast("已复制入参")
							})
						})
						ui.Column().Style(
							s.Width(s.Fill), s.Padding(8), s.Radius(6),
							s.Background(s.Palette.Background),
							s.BorderWidth(1), s.BorderColor(s.Palette.Border),
						).Children(func() {
							ui.Text(func() string { return row.Tool.Get().Arguments }).
								Selectable().
								Style(theme.CodeMono)
						})
					})
				})

				ui.Show(func() bool { return row.Tool.Get().Output != "" }, func() {
					ui.Column().Style(s.Gap(4), s.Width(s.Fill)).Children(func() {
						ui.Text(func() string {
							if row.Tool.Get().IsError {
								return "错误输出"
							}
							return "输出"
						}).Style(theme.Muted)

						ui.Column().Style(
							s.Width(s.Fill), s.Padding(8), s.Radius(6),
							s.Background(s.Palette.Background),
							s.BorderWidth(1), s.BorderColor(s.Palette.Border),
						).Children(func() {
							ui.Text(func() string {
								out := row.Tool.Get().Output
								if row.ShowFull.Get() {
									return out
								}
								preview, _, _ := state.TruncateOutput(out, state.ToolOutputTruncateBytes)
								return preview
							}).Selectable().Style(theme.CodeMono)
						})

						ui.Show(func() bool {
							return len(row.Tool.Get().Output) > state.ToolOutputTruncateBytes
						}, func() {
							ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Show(func() bool { return !row.ShowFull.Get() }, func() {
									ui.Text(func() string {
										_, _, totalKiB := state.TruncateOutput(row.Tool.Get().Output, state.ToolOutputTruncateBytes)
										return fmt.Sprintf("输出已截断（共 %.1f KiB）", totalKiB)
									}).Style(theme.Muted)
								})
								ui.Button(func() string {
									if row.ShowFull.Get() {
										return "收起"
									}
									return "显示全部"
								}).OnClick(func() {
									row.ShowFull.Update(func(v bool) bool { return !v })
								})
							})
						})
					})
				})
			})
		})
	})
}
