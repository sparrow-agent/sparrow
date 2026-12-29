package settings

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

func renderExtensionsTab(st *state.SettingsState) {
	shadowedOpen := ui.NewSignal(false)
	warningsOpen := ui.NewSignal(false)
	confirmProbePlugin := ui.NewSignal[*config.PluginSummary](nil)

	// Explicit confirmation dialog before executing a plugin binary to read its manifest.
	ui.DialogFor(confirmProbePlugin, func(pl *config.PluginSummary, panel ui.Element) {
		panel.Style(s.Width(480), s.MaxWidth(s.Percent(92)), s.Padding(22), s.Gap(14))
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(theme.IconAlertCircle).Style(s.Width(18), s.Height(18), s.TextColor(theme.Colors.StatusWarning))
			ui.Text("运行插件并读取清单？").Style(theme.TypeTitle)
		})
		ui.Text("将启动以下可执行文件以读取其 Manifest（5 秒超时），请确认来源可信：").Style(theme.Body)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Gap(4),
			s.Radius(theme.RadiusList),
			s.Background(theme.Colors.SurfaceGroup),
			s.BorderWidth(1),
			s.BorderColor(theme.Colors.BorderSubtle),
		).Children(func() {
			ui.Text(pl.Name).Style(theme.TypeLabel)
			ui.Text(pl.Path).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
		})
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			components.ActionButton("取消", components.VariantSecondary, func() {
				confirmProbePlugin.Set(nil)
			})
			components.ActionButton("确认运行并读取", components.VariantPrimary, func() {
				path := pl.Path
				confirmProbePlugin.Set(nil)
				st.ProbePlugin(path)
			})
		})
	})

	// Skill detail preview dialog
	ui.DialogFor(st.SelectedSkill, func(detail *config.SkillDetail, panel ui.Element) {
		panel.Style(s.Width(680), s.MaxWidth(s.Percent(96)), s.Gap(12))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(detail.Name).Style(theme.Subtitle)
				ui.Text(detail.Path).Style(theme.Muted, s.SingleLine(true))
			})
			ui.Button("关闭").OnClick(func() {
				st.SelectedSkill.Set(nil)
			})
		})
		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(460)).Children(func() {
			markdown.View(detail.Body, &markdown.Options{OnLink: components.BlockLink})
		})
	})

	// Template body preview dialog
	ui.DialogFor(st.SelectedTemplate, func(tpl *state.TemplatePreview, panel ui.Element) {
		panel.Style(s.Width(680), s.MaxWidth(s.Percent(96)), s.Gap(12))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(tpl.Summary.Name).Style(theme.Subtitle)
				ui.Text(tpl.Summary.Path).Style(theme.Muted, s.SingleLine(true))
			})
			ui.Button("关闭").OnClick(func() {
				st.SelectedTemplate.Set(nil)
			})
		})
		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(460)).Children(func() {
			ui.Text(tpl.Body).Selectable().Style(theme.Mono)
		})
	})

	skillCols := []ui.TableColumn{
		{Title: "Name", Width: 150},
		{Title: "Scope", Width: 80},
		{Title: "Description", MinWidth: 200},
		{Title: "Model", Width: 120},
		{Title: "模型调用", Width: 80},
		{Title: "操作", Width: 80, Fixed: true},
	}
	tplCols := []ui.TableColumn{
		{Title: "Name", Width: 160},
		{Title: "Tier", Width: 80},
		{Title: "ArgumentHint", Width: 140},
		{Title: "Description", MinWidth: 200},
		{Title: "操作", Width: 80, Fixed: true},
	}
	pluginCols := []ui.TableColumn{
		{Title: "Name", Width: 150},
		{Title: "可执行", Width: 70},
		{Title: "启用", Width: 70},
		{Title: "路径", MinWidth: 180},
		{Title: "操作", Width: 170, Fixed: true},
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(10), s.Padding(4, 0)).Children(func() {
		ui.Tabs(st.ExtSubTab, "Skills", "Prompt Templates", "Plugins")

		ui.Show(func() bool { return st.Extensions.Get().ProjectTrustSkipped }, func() {
			ui.Row().Style(theme.BannerWarning, s.Align(s.Center)).Children(func() {
				ui.Text("当前项目目录尚未信任，已跳过项目级 .sparrow/skills 与 .sparrow/prompts 扫描。").
					Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
			})
		})

		ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.TabPanels(
				st.ExtSubTab,
				func() {
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8)).Children(func() {
						ui.Table(func() []config.SkillSummary {
							return st.Extensions.Get().Skills
						}, func(sk config.SkillSummary) string {
							return sk.Path
						}, skillCols, func(sk config.SkillSummary, col int) {
							switch col {
							case 0:
								ui.Text(sk.Name).Style(s.SingleLine(true))
							case 1:
								ui.Text(string(sk.Scope)).Style(theme.Muted)
							case 2:
								ui.Text(sk.Description).Style(theme.Body, s.SingleLine(true))
							case 3:
								ui.Text(sk.Model).Style(theme.Muted, s.SingleLine(true))
							case 4:
								if sk.DisableModelInvocation {
									ui.Text("已禁用").Style(s.FontSize(11), s.TextColor(s.Palette.Warning))
								} else {
									ui.Text("启用").Style(s.FontSize(11), s.TextColor(s.Palette.Success))
								}
							case 5:
								p := sk.Path
								ui.Button("查看").
									Disabled(st.LoadingSkill.Get).
									OnClick(func() {
										st.LoadSkillDetail(p)
									})
							}
						}).Label("Skills 列表").Style(s.Grow(1), s.MinHeight(180), s.Width(s.Fill))
					})
				},
				func() {
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8)).Children(func() {
						ui.Table(func() []config.TemplateSummary {
							return st.Extensions.Get().Templates
						}, func(tp config.TemplateSummary) string {
							return tp.Path
						}, tplCols, func(tp config.TemplateSummary, col int) {
							switch col {
							case 0:
								ui.Text(tp.Name).Style(s.SingleLine(true))
							case 1:
								ui.Text(tp.Tier).Style(theme.Muted)
							case 2:
								ui.Text(tp.ArgumentHint).Style(theme.Mono, s.SingleLine(true))
							case 3:
								ui.Text(tp.Description).Style(theme.Body, s.SingleLine(true))
							case 4:
								tpCopy := tp
								ui.Button("查看").
									Disabled(st.LoadingTemplate.Get).
									OnClick(func() {
										st.LoadTemplateBody(tpCopy)
									})
							}
						}).Label("Prompt Templates 列表").Style(s.Grow(1), s.MinHeight(180), s.Width(s.Fill))

						ui.Show(func() bool { return len(st.Extensions.Get().ShadowedTemplates) > 0 }, func() {
							ui.Collapsible("被覆盖的同名模板", shadowedOpen, func() {
								ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
									ui.For(func() []config.ShadowedResource {
										return st.Extensions.Get().ShadowedTemplates
									}, func(sr config.ShadowedResource) string {
										return sr.Tier + "|" + sr.Name + "|" + sr.Path
									}, func(sr config.ShadowedResource) {
										ui.Text(fmt.Sprintf("%s (%s) — %s", sr.Name, sr.Tier, sr.Path)).Style(theme.Muted)
									})
								})
							})
						})
					})
				},
				func() {
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8)).Children(func() {
						ui.Table(func() []config.PluginSummary {
							return st.Extensions.Get().Plugins
						}, func(pl config.PluginSummary) string {
							return pl.Path
						}, pluginCols, func(pl config.PluginSummary, col int) {
							plCopy := pl
							switch col {
							case 0:
								ui.Text(pl.Name).Style(s.SingleLine(true))
							case 1:
								if pl.Executable {
									ui.Text("是").Style(s.FontSize(12), s.TextColor(s.Palette.Success))
								} else {
									ui.Text("否").Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
								}
							case 2:
								enabledSig := ui.NewSignal(pl.Enabled)
								ui.Watch(func() bool {
									for _, cur := range st.Extensions.Get().Plugins {
										if cur.Path == plCopy.Path {
											return cur.Enabled
										}
									}
									return plCopy.Enabled
								}, func(want, _ bool) {
									if enabledSig.Peek() != want {
										enabledSig.Set(want)
									}
								})
								ui.Switch(enabledSig, "").
									Label("启用插件 " + pl.Name).
									OnChange(func() {
										st.SetPluginEnabled(plCopy, enabledSig.Peek())
									})
							case 3:
								ui.Text(state.ShortenPath(pl.Path)).Style(theme.Mono, s.SingleLine(true))
							case 4:
								ui.Button("运行插件并读取清单…").
									Disabled(func() bool { return st.ProbingPlugin.Get() != "" }).
									OnClick(func() {
										target := plCopy
										confirmProbePlugin.Set(&target)
									})
							}
						}).Label("Plugins 列表").Style(s.Grow(1), s.MinHeight(160), s.Width(s.Fill))

						ui.Show(func() bool { return len(st.Extensions.Get().Plugins) == 0 }, func() {
							ui.Text("当前范围内未发现插件（浏览不会执行任何文件）。").Style(theme.TypeCaption)
						})

						ui.Show(func() bool { return len(st.ProbedPlugins.Get()) > 0 }, func() {
							ui.Column().Style(theme.Card, s.Width(s.Fill), s.MaxHeight(160)).Children(func() {
								ui.Text("已探测的插件 Manifest").Style(theme.Subtitle)
								ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(120)).Children(func() {
									ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
										ui.For(func() []config.PluginDetail {
											m := st.ProbedPlugins.Get()
											out := make([]config.PluginDetail, 0, len(m))
											for _, v := range m {
												out = append(out, v)
											}
											slices.SortFunc(out, func(a, b config.PluginDetail) int {
												return cmp.Compare(a.Path, b.Path)
											})
											return out
										}, func(d config.PluginDetail) string {
											return d.Path
										}, func(d config.PluginDetail) {
											var parts []string
											name := d.ManifestName
											if name == "" {
												name = d.Name
											}
											parts = append(parts, name)
											if d.Version != "" {
												parts = append(parts, "v"+d.Version)
											}
											parts = append(parts, fmt.Sprintf("Tools=%d", len(d.Tools)))
											parts = append(parts, fmt.Sprintf("Commands=%d", len(d.Commands)))
											if len(d.Events) > 0 {
												parts = append(parts, "Events="+strings.Join(d.Events, ","))
											}
											ui.Text(strings.Join(parts, " · ")).Style(theme.Mono)
										})
									})
								})
							})
						})
					})
				},
			)
		})

		// Warnings & MCP placeholder
		ui.Show(func() bool { return len(st.Extensions.Get().Warnings) > 0 }, func() {
			ui.Collapsible("资源扫描告警", warningsOpen, func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
					ui.For(func() []config.ResourceWarning {
						return st.Extensions.Get().Warnings
					}, func(w config.ResourceWarning) string {
						return w.Path + "|" + w.Reason
					}, func(w config.ResourceWarning) {
						ui.Text(w.Path+": "+w.Reason).Style(s.FontSize(11), s.TextColor(s.Palette.Warning))
					})
				})
			})
		})

		ui.Text("MCP 服务器管理（mcp.json / OAuth / tool_search）将在 sparrow-agent Stage 5A 落地后于 Stage 6 接入。").
			Style(theme.Muted)
	})
}
