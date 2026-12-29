// Package settings implements the responsive Settings & Extensions center:
// left 192pt category rail (>= 760pt) switching to top tabs (< 760pt),
// unsaved defaults protection, cross-project pending indicator, and hardened
// Models, Credentials, Directory Trust, Extensions, and Appearance sections.
package settings

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

var settingsCategories = []string{"模型与 Provider", "凭证管理", "目录信任", "扩展", "外观"}

// Options configures host integrations for the Settings view.
type Options struct {
	OnBack            func()
	PickDirectory     func(title string) (string, error)
	OnOpenDiagnostics func()
	ApplyTheme        func(mode theme.Mode, modeSig *ui.Signal[theme.Mode])
	PendingCount      func() int
	OnOpenPending     func()
}

// View renders the full Settings & Extensions center.
func View(st *state.SettingsState, opts Options) {
	if st == nil {
		ui.Column().Style(theme.MainPanel, s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
			ui.Text("设置服务不可用").Style(theme.Subtitle)
			ui.Row().Style(s.Gap(8)).Children(func() {
				if opts.OnOpenDiagnostics != nil {
					ui.Button("环境诊断").OnClick(opts.OnOpenDiagnostics)
				}
				if opts.OnBack != nil {
					ui.Button("← 返回对话").OnClick(opts.OnBack)
				}
			})
		})
		return
	}

	c := ui.Current()
	st.Bind(c)
	winSize := c.Size()

	pendingNavAction := ui.NewSignal("") // "" | "back" | "refresh"
	unsavedOpen := ui.NewSignal(false)
	var saveSeq uint64
	cancelUnsaved := func() {
		saveSeq++
		pendingNavAction.Set("")
		st.ClearLeaveAction()
	}
	ui.Watch(func() bool {
		return pendingNavAction.Get() != "" || st.PendingLeave.Get()
	}, func(on, _ bool) {
		unsavedOpen.Set(on)
	})
	ui.Watch(st.PendingLeave.Get, func(on, _ bool) {
		if on && pendingNavAction.Peek() != "" {
			// External leave request supersedes an in-page Back/Refresh prompt.
			pendingNavAction.Set("")
		}
	})
	ui.Watch(unsavedOpen.Get, func(open, prev bool) {
		if prev && !open && (pendingNavAction.Peek() != "" || st.PendingLeave.Peek()) {
			// Dismissed via Escape or backdrop click: cancel pending leave intent
			// so an in-flight save completion cannot redirect the user afterward.
			cancelUnsaved()
		}
	})

	runNavAction := func(act string) {
		switch act {
		case "back":
			if opts.OnBack != nil {
				opts.OnBack()
			}
		case "refresh":
			st.RefreshAll(st.ActiveCwd.Peek())
		}
	}

	guardNav := func(act string) {
		if st.DefaultsDirty.Peek() {
			st.ClearLeaveAction()
			pendingNavAction.Set(act)
			return
		}
		runNavAction(act)
	}

	// Unsaved defaults guard dialog (handles both in-page Back/Refresh and external exits)
	ui.Dialog(unsavedOpen, func(panel ui.Element) {
		panel.Style(s.Width(440), s.MaxWidth(s.Percent(92)), s.Padding(22), s.Gap(14))
		ui.Text("有尚未保存的默认配置更改").Style(theme.TypeTitle)
		ui.Text("离开或刷新将丢失当前对默认模型或连接参数的未保存修改。").Style(theme.Body)
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8), s.Wrap(true)).Children(func() {
			components.ActionButton("取消", components.VariantSecondary, func() {
				cancelUnsaved()
			})
			components.ActionButton("放弃更改", components.VariantDanger, func() {
				act := pendingNavAction.Peek()
				extFn := st.TakeLeaveAction()
				saveSeq++
				st.DiscardDefaults()
				pendingNavAction.Set("")
				if extFn != nil {
					extFn()
					return
				}
				runNavAction(act)
			})
			components.ActionButton("保存更改", components.VariantPrimary, func() {
				act := pendingNavAction.Peek()
				extSeq := st.LeaveSeq()
				if st.Saving.Peek() {
					return
				}
				saveSeq++
				mySaveSeq := saveSeq
				st.SaveDefaultsWithDone(func(ok bool) {
					if !ok {
						if saveSeq == mySaveSeq {
							cancelUnsaved()
						}
						return
					}
					if saveSeq != mySaveSeq {
						return
					}
					if st.LeaveSeq() != extSeq {
						if latestFn := st.TakeLeaveAction(); latestFn != nil {
							pendingNavAction.Set("")
							latestFn()
						}
						return
					}
					extFn := st.TakeLeaveAction()
					if extFn != nil {
						pendingNavAction.Set("")
						extFn()
						return
					}
					if pendingNavAction.Peek() == act {
						pendingNavAction.Set("")
						runNavAction(act)
					}
				})
			})
		})
	})

	isWide := func() bool {
		w := winSize.Get().Width
		return w == 0 || w >= 760
	}

	renderCategoryPanel := func() {
		ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.TabPanels(
				st.ActiveTab,
				func() { renderModelsTab(st) },
				func() { renderCredentialsTab(st) },
				func() { renderTrustTab(st, opts) },
				func() { renderExtensionsTab(st) },
				func() { renderAppearanceTab(opts) },
			)
		})
	}

	renderFeedbackBanners := func() {
		ui.Show(func() bool { return st.ErrorMsg.Get() != "" }, func() {
			ui.Row().Style(theme.BannerError, s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(func() {
				ui.Text(st.ErrorMsg).Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusDanger), s.Grow(1), s.MinWidth(0))
				components.IconButton(theme.IconClose, "关闭错误", func() {
					st.ErrorMsg.Set("")
				})
			})
		})
		ui.Show(func() bool { return st.NoticeMsg.Get() != "" }, func() {
			ui.Row().Style(
				s.NoShrink(true),
				s.Width(s.Fill),
				s.Padding(6, 12),
				s.Radius(theme.RadiusList),
				s.BorderWidth(1),
				s.BorderColor(theme.Colors.BorderSubtle),
				s.Background(theme.Colors.SurfaceGroup),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
			).Children(func() {
				ui.Text(st.NoticeMsg).Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusSuccess), s.Grow(1), s.MinWidth(0))
				components.IconButton(theme.IconClose, "关闭提示", func() {
					st.NoticeMsg.Set("")
				})
			})
		})
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
		s.Background(theme.Colors.SurfaceCanvas),
	).Children(func() {
		// Top header bar
		ui.Row().DragWindow().Style(
			theme.ToolbarStyle,
			s.Padding(0, 16),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Button("← 返回对话").OnClick(func() {
					guardNav("back")
				})
				ui.Text("设置").Style(theme.TypeTitle)
				ui.Show(func() bool { return st.ConfigSnap.Get().ConfigPath != "" }, func() {
					ui.Text(func() string {
						return state.ShortenPath(st.ConfigSnap.Get().ConfigPath)
					}).Style(theme.Muted, s.SingleLine(true), s.MinWidth(0))
				})
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
				if opts.PendingCount != nil && opts.OnOpenPending != nil {
					ui.Show(func() bool { return opts.PendingCount() > 0 }, func() {
						ui.ButtonBase().
							Label(func() string { return fmt.Sprintf("待处理 %d", opts.PendingCount()) }).
							Style(
								s.Padding(3, 9),
								s.Radius(theme.RadiusPill),
								s.Background(theme.Colors.StatusWarningBg),
								s.Gap(5),
								s.Align(s.Center),
								s.Cursor(s.CursorPointer),
								theme.FocusRingStyle,
							).
							OnClick(opts.OnOpenPending).
							Children(func() {
								ui.Icon(theme.IconHand).Style(s.Width(13), s.Height(13), s.TextColor(theme.Colors.StatusWarning))
								ui.Text(func() string { return fmt.Sprintf("待处理 %d", opts.PendingCount()) }).
									Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(theme.Colors.StatusWarning), theme.TabularNums)
							})
					})
				}
				if opts.OnOpenDiagnostics != nil {
					ui.Button("环境诊断").OnClick(opts.OnOpenDiagnostics)
				}
				ui.Show(func() bool { return st.Loading.Get() || st.Saving.Get() }, func() {
					ui.Spinner().Label("同步中")
				})
				ui.Button("刷新").
					Disabled(st.Loading.Get).
					OnClick(func() {
						guardNav("refresh")
					})
			})
		})

		// Adaptive body: 192pt left category rail (>=760pt) vs top tabs (<760pt)
		ui.Show(isWide, func() {
			ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
				ui.Column().Style(
					s.Width(192),
					s.Height(s.Fill),
					s.NoShrink(true),
					s.Padding(12, 10),
					s.Gap(4),
					s.Background(theme.Colors.SurfaceSidebar),
					s.BorderWidth(0, 1, 0, 0),
					s.BorderColor(theme.Colors.BorderSubtle),
				).Children(func() {
					for idx, label := range settingsCategories {
						i := idx
						name := label
						ui.ButtonBase().
							Label(name).
							Style(s.Dynamic(func() s.Attr {
								if st.ActiveTab.Get() == i {
									return theme.NavRowSelected
								}
								return theme.NavRow
							})).
							OnClick(func() { st.ActiveTab.Set(i) }).
							Children(func() {
								ui.Text(name).Style(s.FontSize(13.5), s.FontWeight(s.Medium), s.SingleLine(true))
							})
					}
				})

				ui.Column().Style(
					s.Grow(1),
					s.MinWidth(0),
					s.MinHeight(0),
					s.Height(s.Fill),
					s.Padding(16, 24),
					s.Gap(10),
				).Children(func() {
					renderFeedbackBanners()
					renderCategoryPanel()
				})
			})
		}, func() {
			ui.Column().Style(
				s.Grow(1),
				s.MinHeight(0),
				s.Width(s.Fill),
				s.Padding(12, 16),
				s.Gap(10),
			).Children(func() {
				ui.Tabs(st.ActiveTab, settingsCategories...)
				renderFeedbackBanners()
				renderCategoryPanel()
			})
		})

		// Sticky bottom unsaved bar when top-level default edits have not been saved
		ui.Show(st.DefaultsDirty.Get, func() {
			ui.Row().Style(
				s.NoShrink(true),
				s.Width(s.Fill),
				s.Padding(10, 20),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(12),
				s.BorderWidth(1, 0, 0, 0),
				s.BorderColor(theme.Colors.BorderSubtle),
				s.Background(theme.Colors.SurfaceGroup),
			).Children(func() {
				ui.Text("默认配置有未保存的更改").Style(theme.TypeMetaSelected)
				ui.Row().Style(s.Gap(8)).Children(func() {
					components.ActionButton("放弃更改", components.VariantSecondary, st.DiscardDefaults)
					components.ActionButton("保存更改", components.VariantPrimary, st.SaveDefaults)
				})
			})
		})
	})
}

func renderAppearanceTab(opts Options) {
	mode := ui.NewSignal(theme.CurrentMode())
	applyTheme := opts.ApplyTheme
	if applyTheme == nil {
		applyTheme = theme.Apply
	}

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(640), s.Padding(8, 0), s.Gap(20)).Children(func() {
		ui.Column().Style(s.Gap(8)).Children(func() {
			ui.Text("主题外观").Style(theme.TypeSection)
			ui.Text("选择跟随系统、浅色或深色主题。切换立即生效，不会丢失当前草稿或阅读位置。").Style(theme.TypeMeta)
			ui.Row().Style(s.Gap(8), s.Padding(4, 0)).Children(func() {
				themeModeButton("跟随系统", theme.ModeSystem, mode, applyTheme)
				themeModeButton("浅色", theme.ModeLight, mode, applyTheme)
				themeModeButton("深色", theme.ModeDark, mode, applyTheme)
			})
		})

		ui.Column().Style(theme.Card, s.Gap(10)).Children(func() {
			ui.Text("当前配色预览").Style(theme.TypeLabel)
			ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
				ui.Box().Style(theme.UserBubble).Children(func() {
					ui.Text("帮我检查会话搜索的防抖逻辑。").Style(s.FontSize(14), s.TextColor(theme.Colors.MessageOnUser))
				})
			})
			ui.Text("已添加 200 ms 防抖处理，清空搜索框时会立即恢复列表。").Style(theme.TypeBody)
		})
	})
}

func themeModeButton(label string, target theme.Mode, mode *ui.Signal[theme.Mode], apply func(theme.Mode, *ui.Signal[theme.Mode])) {
	ui.ButtonBase().
		Label(label).
		Style(s.Dynamic(func() s.Attr {
			if mode.Get() == target {
				return theme.BtnPrimary
			}
			return theme.BtnSecondary
		})).
		OnClick(func() { apply(target, mode) }).
		Children(func() {
			ui.Text(label).Style(s.NoWrap(true))
		})
}
