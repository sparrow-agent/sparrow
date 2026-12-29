package theme_test

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/theme"
)

func TestSemanticTokensAndIconsInitialized(t *testing.T) {
	colors := []struct {
		name string
		c    s.Color
	}{
		{"SurfaceCanvas", theme.Colors.SurfaceCanvas},
		{"SurfaceSidebar", theme.Colors.SurfaceSidebar},
		{"SurfaceGroup", theme.Colors.SurfaceGroup},
		{"SurfaceHover", theme.Colors.SurfaceHover},
		{"SurfaceSelected", theme.Colors.SurfaceSelected},
		{"SurfacePressed", theme.Colors.SurfacePressed},
		{"TextPrimary", theme.Colors.TextPrimary},
		{"TextSecondary", theme.Colors.TextSecondary},
		{"TextMuted", theme.Colors.TextMuted},
		{"BorderSubtle", theme.Colors.BorderSubtle},
		{"BorderControl", theme.Colors.BorderControl},
		{"ActionPrimary", theme.Colors.ActionPrimary},
		{"ActionHover", theme.Colors.ActionHover},
		{"ActionPressed", theme.Colors.ActionPressed},
		{"ActionOnPrimary", theme.Colors.ActionOnPrimary},
		{"MessageUser", theme.Colors.MessageUser},
		{"MessageOnUser", theme.Colors.MessageOnUser},
		{"StatusSuccess", theme.Colors.StatusSuccess},
		{"StatusInfo", theme.Colors.StatusInfo},
		{"StatusWarning", theme.Colors.StatusWarning},
		{"StatusWarningBg", theme.Colors.StatusWarningBg},
		{"StatusDanger", theme.Colors.StatusDanger},
		{"StatusDangerBg", theme.Colors.StatusDangerBg},
		{"FocusRing", theme.Colors.FocusRing},
		{"CodeKeyword", theme.Colors.CodeKeyword},
		{"CodeNumber", theme.Colors.CodeNumber},
	}
	for _, tc := range colors {
		if !tc.c.IsSet() {
			t.Fatalf("color token %s is not set", tc.name)
		}
	}

	icons := []*ui.SVG{
		theme.IconBird, theme.IconSidebarToggle, theme.IconInspectorToggle,
		theme.IconCompose, theme.IconSearch, theme.IconInbox, theme.IconSettings,
		theme.IconFolder, theme.IconFolderPlus, theme.IconPlus, theme.IconClose,
		theme.IconMoreHorizontal, theme.IconChevronRight, theme.IconChevronDown,
		theme.IconGitBranch, theme.IconExport, theme.IconCopy, theme.IconCheck,
		theme.IconHand, theme.IconShield, theme.IconAlertCircle, theme.IconTrash,
		theme.IconLayers, theme.IconCheckCircle, theme.IconArrowUpRight,
		theme.IconArrowUp, theme.IconStop, theme.IconMinimize, theme.IconTerminal,
		theme.IconDiag,
	}
	for i, ic := range icons {
		if ic == nil {
			t.Fatalf("icon index %d is nil", i)
		}
	}
}

func TestSharedControlsLightAndDarkSmoke(t *testing.T) {
	clicked := 0
	tt := ui.NewTester(func() {
		ui.Column().Style(theme.Page, s.Padding(16), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				components.ActionButton("主要动作", components.VariantPrimary, func() { clicked++ })
				components.ActionButton("次要动作", components.VariantSecondary, func() {})
				components.ActionButton("低频文字", components.VariantGhost, func() {})
				components.ActionButton("删除", components.VariantDanger, func() {})
				components.IconButton(theme.IconSettings, "设置", func() {})
			})

			ui.Row().Style(s.Gap(8)).Children(func() {
				components.StatusBadge("待审批", components.BadgeWarning)
				components.StatusBadge("失败", components.BadgeDanger)
				components.StatusBadge("完成", components.BadgeSuccess)
				components.StatusBadge("运行中", components.BadgeInfo)
				components.StatusBadge("默认", components.BadgeNeutral)
			})

			// Verify single nav row with long Chinese/English title & group-hover action.
			ui.Row().Group().Style(theme.NavRow, s.Width(240)).Children(func() {
				ui.Text("验证会话恢复逻辑与超长中文 English 混合标题截断表现").
					Style(theme.TypeLabel, s.SingleLine(true), s.Grow(1), s.MinWidth(0))
				ui.Text("待审批").Style(s.FontSize(12), s.TextColor(theme.Colors.StatusWarning), s.NoShrink(true))
				ui.ButtonBase().Label("更多").Style(
					theme.IconBtn,
					s.Width(24), s.Height(24),
					s.Opacity(0),
					s.GroupHover(s.Opacity(1)),
					s.GroupFocusWithin(s.Opacity(1)),
				).Children(func() {
					ui.Icon(theme.IconMoreHorizontal).Style(s.Width(14), s.Height(14))
				})
			})
		})
	}, 640, 320)
	defer tt.Close()

	tt.Frame()
	if err := tt.Click("主要动作"); err != nil {
		t.Fatalf("click primary: %v", err)
	}
	if clicked != 1 {
		t.Fatalf("expected clicked=1, got %d", clicked)
	}

	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		tt.Frame()
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked: %v", untracked)
	}
}
