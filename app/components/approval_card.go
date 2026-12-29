package components

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// ApprovalCard renders the redesigned inline tool approval card matching
// 03-approval.png and UX-SPEC.md §4:
//   - Always shows full command/summary, full wrapped working directory, and
//     un-truncated collapsible JSON arguments.
//   - Primary footer keeps only "拒绝" and "仅允许本次" directly exposed.
//   - "更多允许范围" popover houses "允许本会话" (with instance lifetime warning)
//     and "信任此目录…" (opening a secondary confirmation modal with Cancel first).
//   - Resolved requests collapse into a single-line summary bar recording the
//     actual decision and scope.
func ApprovalCard(row *state.TimelineRow, onResolve func(approvalID string, dec agent.ApprovalDecision)) {
	argsOpen := ui.NewSignal(false)
	scopeOpen := ui.NewSignal(false)
	trustConfirmOpen := ui.NewSignal(false)

	disabled := func() bool {
		ap := row.Approval.Get()
		return ap.Submitting || ap.Status != timeline.ApprovalPending
	}
	resolve := func(dec agent.ApprovalDecision) {
		ap := row.Approval.Peek()
		if ap.Submitting || ap.Status != timeline.ApprovalPending {
			return
		}
		if onResolve != nil {
			onResolve(ap.ApprovalID, dec)
		}
	}

	// Secondary confirmation dialog for persistent directory trust.
	ui.Dialog(trustConfirmOpen, func(panel ui.Element) {
		panel.Style(s.Width(480), s.MaxWidth(s.Percent(92)), s.Padding(22), s.Gap(14))
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(theme.IconShield).Style(s.Width(18), s.Height(18), s.TextColor(theme.Colors.StatusWarning))
			ui.Text("信任此项目目录？").Style(theme.TypeTitle)
		})
		ui.Text("确认后，以下完整路径将被持久化记录为已信任目录：").Style(theme.Body)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Radius(theme.RadiusList),
			s.Background(theme.Colors.SurfaceGroup),
			s.BorderWidth(1),
			s.BorderColor(theme.Colors.BorderSubtle),
		).Children(func() {
			ui.Text(func() string { return row.Approval.Get().WorkingDir }).
				Selectable().
				Style(theme.TypeMonoSmall, s.BreakAll(true))
		})
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			ui.Text("• 今后该目录内的受控工具可能免确认直接执行。").Style(theme.TypeMeta)
			ui.Text("• 将允许扫描该目录下的项目级技能与提示模板。").Style(theme.TypeMeta)
			ui.Text("• 可随时在「设置 → 目录信任」中撤销（撤销后已授予的会话实例权限需完全退出并重启应用后终止）。").Style(theme.TypeMeta)
		})
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8), s.Wrap(true)).Children(func() {
			ActionButton("取消", VariantSecondary, func() {
				trustConfirmOpen.Set(false)
			})
			ui.ButtonBase().
				Label("确认信任此目录").
				Style(theme.BtnPrimary, s.MinHeight(36)).
				Disabled(disabled).
				OnClick(func() {
					trustConfirmOpen.Set(false)
					resolve(agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeDirectory})
				}).
				Children(func() {
					ui.Text("确认信任此目录").Style(s.NoWrap(true))
				})
		})
	})

	ui.Show(func() bool {
		return row.Approval.Get().Status == timeline.ApprovalPending
	}, func() {
		ui.Column().Style(theme.ApprovalCard).Children(func() {
			// Header
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Row().Style(
						s.Width(30), s.Height(30), s.Radius(theme.RadiusPill),
						s.Background(theme.Colors.StatusWarningBg),
						s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
					).Children(func() {
						ui.Icon(theme.IconHand).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.StatusWarning))
					})
					ui.Text(func() string {
						tool := strings.ToLower(strings.TrimSpace(row.Approval.Get().ToolName))
						if tool == "bash" {
							return "允许执行这条命令吗？"
						}
						if name := row.Approval.Get().ToolName; name != "" {
							return fmt.Sprintf("允许执行工具 %s 吗？", name)
						}
						return "允许执行此操作吗？"
					}).Style(theme.TypeSection, s.MinWidth(0))
				})
				StatusBadge("待审批", BadgeWarning)
			})

			// Command / summary box
			ui.Show(func() bool { return row.Approval.Get().Summary != "" }, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.MinHeight(48),
					s.Padding(10, 12),
					s.Radius(theme.RadiusResult),
					s.Background(theme.Colors.SurfaceGroup),
					s.BorderWidth(1),
					s.BorderColor(theme.Colors.BorderSubtle),
					s.Align(s.Center),
					s.Gap(10),
				).Children(func() {
					ui.Icon(theme.IconTerminal).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
					ui.Text(func() string { return row.Approval.Get().Summary }).
						Selectable().
						Style(theme.TypeMono, s.BreakAll(true), s.Grow(1), s.MinWidth(0))
					CopyButton("复制命令", func() string { return row.Approval.Peek().Summary })
				})
			})

			// Working directory
			ui.Show(func() bool { return row.Approval.Get().WorkingDir != "" }, func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Icon(theme.IconFolder).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
					ui.Text(func() string { return row.Approval.Get().WorkingDir }).
						Selectable().
						Style(theme.TypeMonoSmall, s.TextColor(theme.Colors.TextMuted), s.BreakAll(true), s.Grow(1), s.MinWidth(0))
				})
			})

			// Full un-truncated JSON arguments
			ui.Show(func() bool { return row.Approval.Get().Arguments != "" }, func() {
				ui.Collapsible("查看完整参数", argsOpen, func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Padding(10, 12),
						s.Radius(theme.RadiusList),
						s.Background(theme.Colors.SurfaceGroup),
						s.BorderWidth(1),
						s.BorderColor(theme.Colors.BorderSubtle),
						s.Gap(6),
					).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
							CopyButton("复制参数", func() string { return row.Approval.Peek().Arguments })
						})
						ui.Text(func() string { return row.Approval.Get().Arguments }).
							Selectable().
							Style(theme.TypeMonoSmall, s.BreakAll(true))
					})
				})
			})

			// Inline submission error notice with in-place retry while still pending
			ui.Show(func() bool { return row.Approval.Get().ErrorMsg != "" }, func() {
				ui.Row().Style(theme.BannerError, s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Icon(theme.IconAlertCircle).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.StatusDanger), s.NoShrink(true))
					ui.Text(func() string { return row.Approval.Get().ErrorMsg }).
						Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusDanger), s.Grow(1), s.MinWidth(0))
				})
			})

			SectionDivider()

			// Action footer: left "更多允许范围" popover, right "拒绝" + "仅允许本次"
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10), s.Wrap(true)).Children(func() {
				moreBtn := ui.ButtonBase().
					Label("更多允许范围").
					Style(theme.BtnGhost, s.MinHeight(34), s.Padding(0, 8), s.Gap(6)).
					Disabled(disabled).
					OnClick(func() {
						scopeOpen.Update(func(v bool) bool { return !v })
					}).
					Children(func() {
						ui.Text("更多允许范围").Style(s.FontSize(13.5), s.FontWeight(s.Medium), s.NoWrap(true))
						ui.Icon(theme.IconChevronDown).Style(s.Width(14), s.Height(14))
					})

				ui.Popover(moreBtn, scopeOpen, func(panel ui.Element) {
					panel.Style(s.Width(320), s.Padding(6), s.Gap(4), s.Radius(theme.RadiusResult), theme.OverlayPanelStyle)
					ui.ButtonBase().
						Label("允许本会话").
						Style(
							s.Width(s.Fill),
							s.Padding(10, 12),
							s.Radius(theme.RadiusList),
							s.Hover(s.Background(theme.Colors.SurfaceHover)),
							s.Direction(s.Vertical),
							s.Align(s.Start),
							s.Gap(2),
							s.Cursor(s.CursorPointer),
							theme.FocusRingStyle,
						).
						Disabled(disabled).
						OnClick(func() {
							scopeOpen.Set(false)
							resolve(agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeSession})
						}).
						Children(func() {
							ui.Text("允许本会话").Style(theme.TypeLabel)
							ui.Text("有效至当前运行实例结束，撤销目录信任不会清除此授权。").Style(theme.TypeCaption)
						})

					ui.ButtonBase().
						Label("信任此目录…").
						Style(
							s.Width(s.Fill),
							s.Padding(10, 12),
							s.Radius(theme.RadiusList),
							s.Hover(s.Background(theme.Colors.SurfaceHover)),
							s.Direction(s.Vertical),
							s.Align(s.Start),
							s.Gap(2),
							s.Cursor(s.CursorPointer),
							theme.FocusRingStyle,
						).
						Disabled(disabled).
						OnClick(func() {
							scopeOpen.Set(false)
							trustConfirmOpen.Set(true)
						}).
						Children(func() {
							ui.Text("信任此目录…").Style(theme.TypeLabel)
							ui.Text("持久化信任该工作目录，需二次确认。").Style(theme.TypeCaption)
						})
				})

				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.ButtonBase().
						Label("拒绝").
						Style(theme.BtnSecondary, s.MinHeight(36), s.Padding(0, 16)).
						Disabled(disabled).
						OnClick(func() {
							resolve(agent.ApprovalDecision{Allow: false, Reason: "denied by user"})
						}).
						Children(func() {
							ui.Text("拒绝").Style(s.NoWrap(true))
						})
					ui.ButtonBase().
						Label("仅允许本次").
						Style(theme.BtnPrimary, s.MinHeight(36), s.Padding(0, 18)).
						Disabled(disabled).
						OnClick(func() {
							resolve(agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeOnce})
						}).
						Children(func() {
							ui.Show(func() bool { return row.Approval.Get().Submitting }, func() {
								ui.Spinner()
							})
							ui.Text(func() string {
								if row.Approval.Get().Submitting {
									return "提交中…"
								}
								return "仅允许本次"
							}).Style(s.NoWrap(true))
						})
				})
			})
		})
	}, func() {
		ui.Row().Style(theme.NoticeCard, s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.DynamicOn(func() timeline.ApprovalStatus {
				return row.Approval.Get().Status
			}, func(st timeline.ApprovalStatus) {
				switch st {
				case timeline.ApprovalAllowed:
					ui.Icon(theme.IconCheckCircle).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.StatusSuccess), s.NoShrink(true))
				case timeline.ApprovalDenied:
					ui.Icon(theme.IconAlertCircle).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.StatusDanger), s.NoShrink(true))
				default:
					ui.Icon(theme.IconAlertCircle).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
				}
			})
			ui.Text(func() string {
				return formatApprovalResolved(row.Approval.Get())
			}).Style(theme.TypeMeta)
		})
	})
}

func formatApprovalResolved(ap state.ApprovalRowState) string {
	switch ap.Status {
	case timeline.ApprovalAllowed:
		scopeLabel := "仅本次"
		switch ap.Scope {
		case agent.ApprovalScopeSession:
			scopeLabel = "本会话"
		case agent.ApprovalScopeDirectory:
			scopeLabel = "信任该目录"
		}
		if ap.Summary != "" {
			return fmt.Sprintf("✓ 已允许（%s）· %s: %s", scopeLabel, ap.ToolName, ap.Summary)
		}
		return fmt.Sprintf("✓ 已允许（%s）· %s", scopeLabel, ap.ToolName)
	case timeline.ApprovalDenied:
		if ap.Summary != "" {
			return fmt.Sprintf("✕ 已拒绝 · %s: %s", ap.ToolName, ap.Summary)
		}
		return fmt.Sprintf("✕ 已拒绝 · %s", ap.ToolName)
	case timeline.ApprovalAborted:
		return fmt.Sprintf("⊘ 已随运行中止取消 · %s", ap.ToolName)
	default:
		return ap.ToolName
	}
}
