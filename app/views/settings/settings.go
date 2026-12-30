// Package settings implements the responsive desktop settings editor.
package settings

import (
	"fmt"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

type VersionInfo struct{ Version, Commit, Date string }

// Options configures host integrations for the Settings view.
type Options struct {
	Updates                  *UpdateControls
	LogDirectory, LogWarning string
	System                   *SystemControls
	Resident                 *ui.Signal[bool]
	SetResident              func(bool)
	OnBack                   func()
	OnReady                  func(Navigation)
	Version                  VersionInfo
	Warning                  *ui.Signal[string]
	Mode                     *ui.Signal[theme.Mode]
	PickDirectory            func(title string) (string, error)
	OnOpenDiagnostics        func()
	ApplyTheme               func(theme.Mode)
	PendingCount             func() int
	OnOpenPending            func()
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

	nav := navigation(st)
	if opts.OnReady != nil {
		opts.OnReady(nav)
	}
	if opts.Mode == nil {
		opts.Mode = ui.NewSignal(theme.CurrentMode())
	}
	selected := ui.NewMemo(func() int { return slices.Index(categories, st.ActiveTab.Get()) })

	isWide := func() bool {
		w := winSize.Get().Width
		return w == 0 || w >= 760
	}

	renderCategoryPanel := func() {
		ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.TabPanels(
				selected,
				func() { renderGeneralTab(st, opts) },
				func() { renderModelsTab(st) },
				func() { renderCredentialsTab(st) },
				func() { renderTrustTab(st, opts) },
				func() { renderExtensionsTab(st) },
				func() { scrollPage(func() { renderAppearanceTab(opts) }) },
				func() { renderAboutTab(st, opts) },
			)
		})
	}

	renderFeedbackBanners := func() {
		ui.Show(func() bool { return st.ConflictNames() != "" }, func() {
			ui.Column().Style(theme.BannerWarning, s.Gap(6)).Children(func() {
				ui.Text(func() string {
					return st.ConflictNames() + " 的已保存值已更改。请为冲突字段选择要保留的值。"
				}).Style(theme.Body)
				ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
					ui.Button("使用已保存值").OnClick(func() { st.ResolveDefaultsConflict(false) })
					ui.Button("保留我的修改").OnClick(func() { st.ResolveDefaultsConflict(true) })
				})
			})
		})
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
					nav.Leave(opts.OnBack)
				})
				ui.Text("设置").Style(theme.TypeTitle)
				ui.Text(func() string { return projectLabel(st.ActiveCwd.Get()) }).Selectable().Style(theme.Muted, s.SingleLine(true), s.MinWidth(0))
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
				if opts.PendingCount != nil && opts.OnOpenPending != nil {
					ui.Show(func() bool { return opts.PendingCount() == 0 }, func() {
						ui.Text("待审批 0 项").Style(theme.TypeMeta, s.SingleLine(true), theme.TabularNums)
					}, func() {
						ui.ButtonBase().
							Label(func() string { return fmt.Sprintf("待审批 %d 项", opts.PendingCount()) }).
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
								ui.Text(func() string { return fmt.Sprintf("待审批 %d 项", opts.PendingCount()) }).
									Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(theme.Colors.StatusWarning), theme.TabularNums)
							})
					})
				}
				if opts.OnOpenDiagnostics != nil {
					ui.Show(isWide, func() { ui.Button("环境诊断").OnClick(opts.OnOpenDiagnostics) })
				}
				ui.Show(func() bool { return st.Loading.Get() || st.Saving.Get() }, func() {
					ui.Spinner().Label("同步中")
				})
				ui.Button("刷新").
					Disabled(st.Loading.Get).
					OnClick(func() {
						nav.Leave(func() { st.RefreshAll(st.ActiveCwd.Peek()) })
					})
			})
		})

		// Keep the editor mounted when only the navigation layout changes.
		ui.Show(func() bool { return !isWide() }, func() {
			ui.SelectNamed(st.ActiveTab, categories, func(id string) string { return labels[id] }).Label("设置分类").Style(s.Width(s.Fill))
		})
		ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Show(isWide, func() { categoryRail(st.ActiveTab) })
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Height(s.Fill), s.MaxWidth(688), s.Padding(16, 24), s.Gap(10)).Children(func() {
				if opts.Warning != nil {
					ui.Show(func() bool { return opts.Warning.Get() != "" }, func() { ui.Text(opts.Warning).Style(theme.BannerError) })
				}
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
					components.ActionButton("保存更改", components.VariantPrimary, st.SaveDefaults).Disabled(st.DefaultsSaveDisabled)
				})
			})
		})
	})
}

func renderAppearanceTab(opts Options) {
	mode := opts.Mode
	applyTheme := opts.ApplyTheme
	if applyTheme == nil {
		applyTheme = func(m theme.Mode) { theme.Apply(m, mode) }
	}

	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(640), s.Padding(8, 0), s.Gap(20)).Children(func() {
		ui.Column().Style(s.Gap(8)).Children(func() {
			ui.Text("主题外观").Style(theme.TypeSection)
			ui.Text("选择跟随系统、浅色或深色主题。切换立即生效，不会丢失当前草稿或阅读位置。").Style(theme.TypeMeta)
			ui.Row().Style(s.Gap(8), s.Padding(4, 0), s.Wrap(true)).Children(func() {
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

func themeModeButton(label string, target theme.Mode, mode *ui.Signal[theme.Mode], apply func(theme.Mode)) {
	ui.ButtonBase().
		Label(label).
		Style(s.Dynamic(func() s.Attr {
			if mode.Get() == target {
				return theme.BtnPrimary
			}
			return theme.BtnSecondary
		})).
		OnClick(func() { apply(target) }).
		Children(func() {
			ui.Text(label).Style(s.NoWrap(true))
		})
}

func scrollPage(body func()) {
	ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(16)).Children(body)
	})
}

func renderGeneralTab(st *state.SettingsState, opts Options) {
	scrollPage(func() {
		ui.Text("当前项目").Style(theme.TypeSection)
		ui.Text(func() string { return projectLabel(st.ActiveCwd.Get()) }).Selectable().Style(theme.Body)
		ui.Text("配置文件").Style(theme.TypeSection)
		ui.Text(func() string { return st.ConfigSnap.Get().ConfigPath }).Selectable().Style(theme.Body)
		ui.Text("桌面集成").Style(theme.TypeSection)
		if opts.Resident != nil && opts.SetResident != nil {
			ui.Switch(opts.Resident, "关闭最后一个工作窗后继续运行").Disabled(st.Saving.Get).OnChange(func() { opts.SetResident(opts.Resident.Peek()) })
			ui.Text("可从 Dock 恢复窗口。关闭此选项后，关闭最后一个工作窗将请求退出。").Style(theme.TypeMeta)
			opts.System.render(st)
		}
	})
}

type UpdateControls struct {
	Enabled                          bool
	Checks, Downloads, Beta, Ready   *ui.Signal[bool]
	Status                           *ui.Signal[string]
	Check                            func()
	SetChecks, SetDownloads, SetBeta func(bool)
}

func renderAboutTab(st *state.SettingsState, opts Options) {
	c := opts.Updates
	enabled := c != nil && c.Enabled
	ctx := ui.Current()
	scrollPage(func() {
		v := opts.Version
		if v.Version == "" {
			v.Version = "开发版本"
		}
		if v.Commit == "" {
			v.Commit = "未知"
		}
		if v.Date == "" {
			v.Date = "未知"
		}
		ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(12), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("Sparrow " + v.Version).Selectable().Style(theme.TypeSection)
			if enabled {
				ui.Button("检查更新…").Disabled(st.Saving.Get).OnClick(c.Check)
			} else {
				ui.Button("检查更新…").Disabled(true)
			}
		})
		ui.Text("提交 " + v.Commit + "　构建日期 " + v.Date).Selectable().Style(theme.TypeMeta)
		if enabled {
			ui.Text(c.Status.Get).Style(theme.Body)
			disabled := func() bool { return !c.Ready.Get() || st.Saving.Get() }
			ui.Switch(c.Checks, "自动检查更新").Disabled(disabled).OnChange(func() { c.SetChecks(c.Checks.Peek()) })
			ui.Text("自动检查发现新版本时，可在后台下载安装，下次启动时生效。").Style(theme.TypeMeta)
			ui.Switch(c.Downloads, "自动下载安装").Disabled(disabled).OnChange(func() { c.SetDownloads(c.Downloads.Peek()) })
			ui.Switch(c.Beta, "接收 Beta 版本").Disabled(disabled).OnChange(func() { c.SetBeta(c.Beta.Peek()) })
			ui.Text("通道更改对下次检查生效。关闭后仅检查稳定版，不会降级。").Style(theme.TypeMeta)
		} else {
			ui.Text("此构建未启用更新服务或安装位置不可写。请将打包应用复制到可写的应用目录后重试。").Style(theme.Body)
		}
		ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
			ui.Button("打开日志目录").Disabled(opts.LogDirectory == "").OnClick(func() { components.RevealDirectory(ctx, opts.LogDirectory) })
			if opts.OnOpenDiagnostics != nil {
				ui.Button("环境诊断…").OnClick(opts.OnOpenDiagnostics)
			}
		})
		if opts.LogWarning != "" {
			ui.Text(opts.LogWarning).Style(theme.Body)
		} else if opts.LogDirectory == "" {
			ui.Text("开发模式下日志输出到标准错误。").Style(theme.TypeMeta)
		}
	})
}
