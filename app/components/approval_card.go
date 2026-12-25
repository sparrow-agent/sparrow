package components

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// ApprovalCard renders an inline tool approval prompt while pending, and
// collapses into a compact single-line status bar once resolved or aborted.
func ApprovalCard(row *state.TimelineRow, onResolve func(approvalID string, dec agent.ApprovalDecision)) {
	argsOpen := ui.NewSignal(false)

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

	ui.Show(func() bool {
		return row.Approval.Get().Status == timeline.ApprovalPending
	}, func() {
		ui.Column().Style(theme.ApprovalCard).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Width(s.Fill)).Children(func() {
				ui.Text("需要工具执行确认").Style(theme.Subtitle)
				ui.Badge(func() string { return row.Approval.Get().ToolName })
			})

			ui.Show(func() bool { return row.Approval.Get().Summary != "" }, func() {
				ui.Text(func() string { return row.Approval.Get().Summary }).Selectable().Style(theme.Body)
			})

			ui.Show(func() bool { return row.Approval.Get().WorkingDir != "" }, func() {
				ui.Text(func() string {
					return "工作目录：" + row.Approval.Get().WorkingDir
				}).Style(theme.Muted)
			})

			ui.Show(func() bool { return row.Approval.Get().Arguments != "" }, func() {
				ui.Collapsible("查看完整参数", argsOpen, func() {
					ui.Column().Style(
						s.Width(s.Fill), s.Padding(8), s.Radius(6),
						s.Background(s.Palette.Background),
						s.BorderWidth(1), s.BorderColor(s.Palette.Border),
					).Children(func() {
						ui.Text(func() string { return row.Approval.Get().Arguments }).
							Selectable().
							Style(theme.CodeMono)
					})
				})
			})

			ui.Row().Style(s.Gap(8), s.Wrap(true), s.Align(s.Center)).Children(func() {
				ui.PrimaryButton("本次允许").
					Disabled(disabled).
					OnClick(func() {
						resolve(agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeOnce})
					})
				ui.Button("本会话允许").
					Disabled(disabled).
					OnClick(func() {
						resolve(agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeSession})
					})
				ui.Button("信任该目录").
					Disabled(disabled).
					OnClick(func() {
						resolve(agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeDirectory})
					})
				ui.Button("拒绝").
					Disabled(disabled).
					Style(s.BorderColor(s.Palette.Danger), s.TextColor(s.Palette.Danger)).
					OnClick(func() {
						resolve(agent.ApprovalDecision{Allow: false, Reason: "denied by user"})
					})
			})
		})
	}, func() {
		ui.Row().Style(theme.NoticeCard, s.Align(s.Center)).Children(func() {
			ui.Text(func() string {
				return formatApprovalResolved(row.Approval.Get())
			}).Style(theme.Muted)
		})
	})
}

func formatApprovalResolved(ap state.ApprovalRowState) string {
	switch ap.Status {
	case timeline.ApprovalAllowed:
		scopeLabel := "本次"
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
