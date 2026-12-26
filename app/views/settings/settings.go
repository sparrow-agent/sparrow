// Package settings implements the native 4-tab Settings & Extensions center:
// Models & Provider, Redacted Credentials, Directory Trust, and Extensions.
package settings

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

// Options configures host integrations for the Settings view.
type Options struct {
	OnBack        func()
	PickDirectory func(title string) (string, error)
}

// View renders the full Settings & Extensions center with 4 tabs.
func View(st *state.SettingsState, opts Options) {
	if st == nil {
		ui.Column().Style(theme.MainPanel, s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			ui.Text("设置服务不可用").Style(theme.Subtitle)
			if opts.OnBack != nil {
				ui.Button("← 返回对话").OnClick(opts.OnBack)
			}
		})
		return
	}

	c := ui.Current()
	st.Bind(c)

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
		s.Background(s.Palette.Background),
	).Children(func() {
		// Top header bar
		ui.Row().Style(
			s.NoShrink(true),
			s.Width(s.Fill),
			s.Padding(10, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(12),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
			s.Background(s.Palette.Surface),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Button("← 返回对话").OnClick(func() {
					if opts.OnBack != nil {
						opts.OnBack()
					}
				})
				ui.Text("设置").Style(theme.Title)
				ui.Show(func() bool { return st.ConfigSnap.Get().ConfigPath != "" }, func() {
					ui.Text(func() string {
						return state.ShortenPath(st.ConfigSnap.Get().ConfigPath)
					}).Style(theme.Muted, s.SingleLine(true), s.MinWidth(0))
				})
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
				ui.Show(func() bool { return st.Loading.Get() || st.Saving.Get() }, func() {
					ui.Spinner().Label("同步中")
				})
				ui.Button("刷新").
					Disabled(st.Loading.Get).
					OnClick(func() {
						st.RefreshAll(st.ActiveCwd.Peek())
					})
			})
		})

		// Tabs & Panels
		ui.Column().Style(
			s.Grow(1),
			s.MinHeight(0),
			s.Width(s.Fill),
			s.Padding(12, 16),
			s.Gap(10),
		).Children(func() {
			ui.Tabs(st.ActiveTab, "模型与 Provider", "凭证管理", "目录信任", "扩展")

			// Global error/notice feedback
			ui.Show(func() bool { return st.ErrorMsg.Get() != "" }, func() {
				ui.Row().Style(theme.BannerError, s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(func() {
					ui.Text(st.ErrorMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.Grow(1), s.MinWidth(0))
					ui.Button("×").Label("关闭错误").OnClick(func() {
						st.ErrorMsg.Set("")
					})
				})
			})
			ui.Show(func() bool { return st.NoticeMsg.Get() != "" }, func() {
				ui.Row().Style(
					s.NoShrink(true),
					s.Width(s.Fill),
					s.Padding(6, 12),
					s.Radius(6),
					s.BorderWidth(1),
					s.BorderColor(s.Palette.Border),
					s.Background(s.Palette.Surface),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
				).Children(func() {
					ui.Text(st.NoticeMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Success), s.Grow(1), s.MinWidth(0))
					ui.Button("×").Label("关闭提示").OnClick(func() {
						st.NoticeMsg.Set("")
					})
				})
			})

			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
				ui.TabPanels(
					st.ActiveTab,
					func() { renderModelsTab(st) },
					func() { renderCredentialsTab(st) },
					func() { renderTrustTab(st, opts) },
					func() { renderExtensionsTab(st) },
				)
			})
		})
	})
}
