package settings

import (
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

var categories = []string{state.SettingsGeneral, state.SettingsModels, state.SettingsCredentials, state.SettingsTrust, state.SettingsExtensions, state.SettingsAppearance, state.SettingsAbout}
var labels = map[string]string{
	state.SettingsGeneral:     "通用",
	state.SettingsModels:      "模型与连接",
	state.SettingsCredentials: "凭证管理",
	state.SettingsTrust:       "目录信任",
	state.SettingsExtensions:  "扩展",
	state.SettingsAppearance:  "外观",
	state.SettingsAbout:       "关于与更新",
}

// Navigation belongs to a single mounted editor. Call only on its UI context.
type Navigation struct {
	Open  func(cwd, category string)
	Leave func(after func())
	Busy  func() bool
}

func projectLabel(cwd string) string {
	if cwd == "" {
		return "未选择项目"
	}
	return cwd
}

func navigation(st *state.SettingsState) Navigation {
	c := ui.Current()
	confirm := ui.NewSignal(false)
	target := ui.NewSignal("")
	var category string

	// Preserve modal input. Only the editor that owns the form can save it.
	saving := func() bool { return st.Saving.Peek() || len(st.TrustPending.Peek()) != 0 }
	prompting := func() bool { return st.PendingLeave.Peek() || confirm.Peek() }
	busy := func() bool {
		return saving() || prompting() || c.FocusInOverlay() || st.CredModal.Peek() != nil || st.EditingModel.Peek() != nil || st.DiscoverOpen.Peek()
	}
	blocked := func() bool {
		if !busy() {
			return false
		}
		if saving() {
			c.Toast("正在保存，请稍后再试")
		} else if !prompting() {
			c.Toast("请先完成或取消当前操作")
		}
		return true
	}
	guard := func(fn func()) {
		if fn != nil && !st.RequestLeave(fn) {
			fn()
		}
	}
	leave := func(fn func()) {
		if !blocked() {
			guard(fn)
		}
	}
	ui.Dialog(confirm, func(panel ui.Element) {
		panel.Style(s.Width(440), s.MaxWidth(s.Percent(92)), s.Padding(22), s.Gap(14))
		ui.Text("切换设置对应的项目？").Style(theme.TypeTitle)
		ui.Text(func() string { return "当前项目　" + projectLabel(st.ActiveCwd.Get()) }).Selectable().Style(theme.Body)
		ui.Text(func() string { return "目标项目　" + projectLabel(target.Get()) }).Selectable().Style(theme.Body)
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(func() { confirm.Set(false) })
			ui.PrimaryButton("切换项目").OnClick(func() {
				cwd, tab := target.Peek(), category
				confirm.Set(false)
				guard(func() {
					st.RefreshAll(cwd)
					if tab != "" {
						st.ActiveTab.Set(tab)
					}
				})
			})
		})
	})
	ui.Watch(st.PendingLeave.Get, func(open, prev bool) {
		if prev && !open {
			st.ClearLeaveAction()
		}
	})
	finish := func() {
		if fn := st.TakeLeaveAction(); fn != nil {
			fn()
		}
	}
	ui.Dialog(st.PendingLeave, func(panel ui.Element) {
		panel.Style(s.Width(440), s.MaxWidth(s.Percent(92)), s.Padding(22), s.Gap(14))
		ui.Text("有尚未保存的默认配置更改").Style(theme.TypeTitle)
		ui.Text("离开或刷新将丢失当前对默认模型或连接参数的未保存修改。").Style(theme.Body)
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8), s.Wrap(true)).Children(func() {
			components.ActionButton("取消", components.VariantSecondary, st.ClearLeaveAction)
			components.ActionButton("放弃更改", components.VariantDanger, func() {
				if !st.Saving.Peek() {
					st.DiscardDefaults()
					finish()
				}
			})
			components.ActionButton("保存更改", components.VariantPrimary, func() {
				if st.Saving.Peek() {
					return
				}
				seq := st.LeaveSeq()
				st.SaveDefaultsWithDone(func(ok bool) {
					if !st.PendingLeave.Peek() || seq != st.LeaveSeq() {
						return
					}
					if !ok {
						st.ClearLeaveAction()
						st.ActiveTab.Set(state.SettingsModels)
						return
					}
					finish()
				})
			})
		})
	})
	return Navigation{Busy: busy, Leave: leave, Open: func(cwd, tab string) {
		if tab != "" && !slices.Contains(categories, tab) {
			return
		}
		if cwd == st.ActiveCwd.Peek() && tab == "" {
			return
		}
		if blocked() {
			return
		}
		if cwd == st.ActiveCwd.Peek() {
			st.ActiveTab.Set(tab)
			return
		}
		category = tab
		target.Set(cwd)
		confirm.Set(true)
	}}
}

func categoryRail(active *ui.Signal[string]) {
	idx := ui.NewSignal(slices.Index(categories, active.Peek()))
	ui.Watch(active.Get, func(id, _ string) { idx.Set(slices.Index(categories, id)) })
	ui.Watch(idx.Get, func(i, _ int) {
		if i >= 0 && i < len(categories) {
			active.Set(categories[i])
		}
	})
	tabs := ui.TabsBase(idx)
	tabs.List.Style(s.Direction(s.Vertical), s.Width(192), s.Height(s.Fill), s.NoShrink(true), s.Padding(12, 10), s.Gap(4), s.Background(theme.Colors.SurfaceSidebar), s.BorderWidth(0, 1, 0, 0), s.BorderColor(theme.Colors.BorderSubtle)).Children(func() {
		for _, id := range categories {
			tabs.Tab().Label(labels[id]).Style(s.Dynamic(func() s.Attr {
				if active.Get() == id {
					return theme.NavRowSelected
				}
				return theme.NavRow
			}), s.MinHeight(32)).Children(func() {
				ui.Text(labels[id]).Style(s.FontSize(13.5), s.FontWeight(s.Medium), s.SingleLine(true))
			})
		}
	})
}
