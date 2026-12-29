package settings

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

var (
	protocolOptions = []string{"", "openai", "openai/resp_api", "anthropic"}
	badgeOptions    = []string{"", "preset", "local", "draft", "custom"}
	thinkingOptList = append([]string{""}, state.ThinkingLevels...)
)

func protocolDisplayName(v string) string {
	switch v {
	case "":
		return "（自动 / 默认）"
	case "openai":
		return "openai (Chat Completions)"
	case "openai/resp_api":
		return "openai/resp_api (Responses API)"
	case "anthropic":
		return "anthropic (Messages API)"
	default:
		return v
	}
}

func badgeDisplayName(v string) string {
	if v == "" {
		return "（无）"
	}
	return v
}

func thinkingDisplayName(v string) string {
	if v == "" {
		return "（继承默认）"
	}
	return v
}

type modelRow struct {
	Key   string
	Entry config.ModelEntry
}

func modelRowKey(m config.ModelEntry) string {
	return strings.ToLower(strings.TrimSpace(m.Provider)) + "\x00" + strings.TrimSpace(m.ID)
}

func renderModelsTab(st *state.SettingsState) {
	diagOpen := ui.NewSignal(true)

	// Add/Edit Model Modal
	ui.DialogFor(st.EditingModel, func(draft *state.ModelDraft, panel ui.Element) {
		panel.Style(s.Width(620), s.MaxWidth(s.Percent(96)), s.Gap(12))
		title := "添加模型"
		if draft.IsEdit {
			title = "编辑模型"
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text(title).Style(theme.Subtitle)
			ui.Button("关闭").OnClick(st.CloseModelDialog)
		})
		ui.Show(func() bool { return draft.ErrorMsg.Get() != "" }, func() {
			ui.Text(draft.ErrorMsg).Style(s.FontSize(12), s.TextColor(theme.Colors.StatusDanger))
		})
		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(460)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				ui.Form(func() {
					ui.Field("ID", func() {
						ui.TextInput(draft.ID).Placeholder("例如：claude-sonnet-4").Style(s.Width(s.Fill))
					})
					ui.Field("显示名", func() {
						ui.TextInput(draft.Label).Placeholder("可选显示名称").Style(s.Width(s.Fill))
					})
					ui.Field("Provider", func() {
						ui.TextInput(draft.Provider).Placeholder("anthropic / openai / openrouter / ollama").Style(s.Width(s.Fill))
					})
					ui.Field("Protocol", func() {
						ui.SelectNamed(draft.Protocol, protocolOptions, protocolDisplayName)
					})
					ui.Field("BaseURL", func() {
						ui.TextInput(draft.BaseURL).Placeholder("可选端点地址").Style(s.Width(s.Fill))
					})
					ui.Field("Credential", func() {
						ui.TextInput(draft.Credential).Placeholder("命名凭证引用（如 openai_key）").Style(s.Width(s.Fill))
					})
					ui.Field("ThinkingLevel", func() {
						ui.SelectNamed(draft.ThinkingLevel, thinkingOptList, thinkingDisplayName)
					})
					ui.Field("上下文窗口", func() {
						ui.TextInput(draft.ContextWindow).Placeholder("如 200K / 1M / 128000").Style(s.Width(s.Fill))
					})
					ui.Field("Rank", func() {
						ui.TextInput(draft.Rank).Placeholder("数字越大越靠前").Style(s.Width(160))
					})
					ui.Field("Badge", func() {
						ui.SelectNamed(draft.Badge, badgeOptions, badgeDisplayName)
					})
					ui.Field("Tags", func() {
						ui.TextInput(draft.Tags).Placeholder("逗号分隔，如 vision, local").Style(s.Width(s.Fill))
					})
				})

				ui.Collapsible("高级参数", draft.AdvancedOpen, func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(10), s.Padding(6, 0)).Children(func() {
						ui.Text("Sampling 参数（按思考等级）").Style(theme.Muted)
						ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
							ui.Select(draft.SamplingLevel, state.ThinkingLevels).
								Label("Sampling 思考等级").
								OnChange(func() {
									draft.LoadSamplingLevelDraft(draft.SamplingLevel.Peek())
								})
							ui.TextInput(draft.SamplingTemp).Placeholder("temperature").Style(s.Width(110))
							ui.TextInput(draft.SamplingTopP).Placeholder("top_p").Style(s.Width(110))
							ui.Button("应用到此等级").OnClick(func() {
								if err := draft.ApplySamplingLevelDraft(); err != nil {
									draft.ErrorMsg.Set(err.Error())
								}
							})
						})
						ui.Text("仅更新当前表单草稿，点击底部「保存模型」后统一落盘。").Style(theme.TypeCaption)
						ui.Text(func() string {
							sm := draft.SamplingMap.Get()
							if len(sm) == 0 {
								return "暂无已保存的 Sampling 覆盖"
							}
							var parts []string
							for _, k := range slices.Sorted(maps.Keys(sm)) {
								v := sm[k]
								tStr, pStr := "-", "-"
								if v.Temperature != nil {
									tStr = strconv.FormatFloat(*v.Temperature, 'f', -1, 64)
								}
								if v.TopP != nil {
									pStr = strconv.FormatFloat(*v.TopP, 'f', -1, 64)
								}
								parts = append(parts, fmt.Sprintf("%s(t=%s,p=%s)", k, tStr, pStr))
							}
							return "已配置：" + strings.Join(parts, " · ")
						}).Style(theme.Muted)

						ui.Box().Style(theme.Rule)
						ui.Text("Compaction Budget").Style(theme.Muted)
						ui.Form(func() {
							ui.Field("max_context", func() {
								ui.TextInput(draft.CompactionMaxContext).Placeholder("如 180K / 80%").Style(s.Width(200))
							})
							ui.Field("reserved", func() {
								ui.TextInput(draft.CompactionReserved).Placeholder("如 20K / 10%").Style(s.Width(200))
							})
						})

						ui.Box().Style(theme.Rule)
						ui.Text("Image Input Limits").Style(theme.Muted)
						ui.Form(func() {
							ui.Field("max_width_px", func() {
								ui.TextInput(draft.ImageMaxWidth).Placeholder("如 1568").Style(s.Width(160))
							})
							ui.Field("max_height_px", func() {
								ui.TextInput(draft.ImageMaxHeight).Placeholder("如 1568").Style(s.Width(160))
							})
							ui.Field("max_bytes", func() {
								ui.TextInput(draft.ImageMaxBytes).Placeholder("字节上限").Style(s.Width(160))
							})
						})
					})
				})
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(st.CloseModelDialog)
			ui.PrimaryButton("保存模型").
				Disabled(st.Saving.Get).
				OnClick(st.SaveModelDraft)
		})
	})

	// Ensure Escape or backdrop dismissal cancels and invalidates in-flight discovery.
	ui.Watch(st.DiscoverOpen.Get, func(open, prev bool) {
		if prev && !open {
			st.CloseDiscoverDialog()
		}
	})

	// Invalidate stale discovery results immediately whenever connection target or credential changes.
	ui.Watch(func() string {
		return st.DiscoverProvider.Get() + "\x00" + st.DiscoverBaseURL.Get() + "\x00" + st.DiscoverProtocol.Get() + "\x00" + st.DiscoverCredential.Get()
	}, func(_, prev string) {
		if prev != "" {
			st.ClearDiscoveredResults()
		}
	})

	// Discover Models Modal
	ui.Dialog(st.DiscoverOpen, func(panel ui.Element) {
		panel.Style(s.Width(640), s.MaxWidth(s.Percent(96)), s.Gap(12))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("在线发现模型").Style(theme.Subtitle)
			ui.Button("关闭").OnClick(st.CloseDiscoverDialog)
		})

		ui.Row().Style(s.Gap(6), s.Wrap(true)).Children(func() {
			for _, preset := range []string{"OpenRouter", "Ollama", "llama.cpp"} {
				p := preset
				ui.Button(p).OnClick(func() {
					st.ApplyDiscoverPreset(p)
				})
			}
		})

		ui.Form(func() {
			ui.Field("Provider", func() {
				ui.TextInput(st.DiscoverProvider).Style(s.Width(s.Fill))
			})
			ui.Field("BaseURL", func() {
				ui.TextInput(st.DiscoverBaseURL).Style(s.Width(s.Fill))
			})
			ui.Field("Protocol", func() {
				ui.SelectNamed(st.DiscoverProtocol, protocolOptions, protocolDisplayName)
			})
			ui.Field("Credential", func() {
				ui.TextInput(st.DiscoverCredential).Placeholder("可选命名凭证引用").Style(s.Width(s.Fill))
			})
		})

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.PrimaryButton("拉取模型").
					Disabled(st.Discovering.Get).
					OnClick(st.RunDiscoverModels)
				ui.Show(st.Discovering.Get, func() {
					ui.Spinner().Label("拉取中")
				})
			})
			ui.Row().Style(s.Gap(6)).Children(func() {
				ui.Button("全选").OnClick(func() { st.SelectAllDiscovered(true) })
				ui.Button("清空").OnClick(func() { st.SelectAllDiscovered(false) })
			})
		})

		ui.Show(func() bool { return st.DiscoverError.Get() != "" }, func() {
			ui.Text(st.DiscoverError).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Height(220), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Radius(6)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(8), s.Gap(4)).Children(func() {
				ui.Show(func() bool { return len(st.Discovered.Get()) == 0 }, func() {
					ui.Text("暂无拉取结果").Style(theme.Muted)
				})
				ui.For(st.Discovered.Get, func(m config.ModelEntry) string {
					return state.DiscoveredKey(m)
				}, func(m config.ModelEntry) {
					key := state.DiscoveredKey(m)
					checked := ui.NewSignal(st.DiscoverSelected.Peek()[key])
					ui.Watch(func() bool {
						return st.DiscoverSelected.Get()[key]
					}, func(want, _ bool) {
						if checked.Peek() != want {
							checked.Set(want)
						}
					})
					label := m.ID
					if m.Label != "" && m.Label != m.ID {
						label = m.Label + " (" + m.ID + ")"
					}
					ui.Checkbox(checked, label).OnChange(func() {
						st.ToggleDiscoveredModel(key, checked.Peek())
					})
				})
			})
		})

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(st.CloseDiscoverDialog)
			ui.PrimaryButton("导入选中项").
				Disabled(func() bool { return st.Saving.Get() || st.DiscoverSelectedCount.Get() == 0 }).
				OnClick(st.ImportSelectedModels)
		})
	})

	rowsMemo := ui.NewMemoFunc(func() []modelRow {
		list := st.Models.Get()
		out := make([]modelRow, len(list))
		for i, m := range list {
			out[i] = modelRow{Key: modelRowKey(m), Entry: m}
		}
		return out
	}, nil)

	findModel := func(key string) (config.ModelEntry, bool) {
		for _, m := range st.Models.Peek() {
			if modelRowKey(m) == key {
				return m, true
			}
		}
		return config.ModelEntry{}, false
	}

	cols := []ui.TableColumn{
		{Title: "ID", Width: 170, MinWidth: 100},
		{Title: "显示名", Width: 150, MinWidth: 80},
		{Title: "Provider", Width: 100},
		{Title: "Badge", Width: 70},
		{Title: "Rank", Width: 60, Align: s.End},
		{Title: "Thinking", Width: 80},
		{Title: "上下文", Width: 80, Align: s.End},
		{Title: "操作", Width: 190, Fixed: true},
	}

	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(4, 0, 16, 0)).Children(func() {
			// Diagnostics banner
			ui.Show(func() bool { return len(st.Diagnostics.Get()) > 0 }, func() {
				ui.Column().Style(theme.BannerWarning).Children(func() {
					ui.Collapsible("配置校验诊断", diagOpen, func() {
						ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
							ui.For(st.Diagnostics.Get, func(d config.Diagnostic) string {
								return string(d.Severity) + "|" + d.Field + "|" + d.Message
							}, func(d config.Diagnostic) {
								col := s.Palette.Warning
								tag := "[警告]"
								if d.Severity == config.SeverityError {
									col = s.Palette.Danger
									tag = "[错误]"
								}
								ui.Text(fmt.Sprintf("%s %s: %s", tag, d.Field, d.Message)).
									Style(s.FontSize(12), s.TextColor(col))
							})
						})
					})
				})
			})

			// Default config card
			ui.Column().Style(theme.Card, s.Width(s.Fill)).Children(func() {
				ui.Text("默认配置").Style(theme.Subtitle)
				ui.Form(func() {
					ui.Field("默认模型", func() {
						ui.Select(st.DefaultModel, st.DefaultModelOptions.Get).Style(s.MinWidth(240))
					})
					ui.Field("默认思考等级", func() {
						ui.Select(st.DefaultThinking, state.ThinkingLevels).Style(s.MinWidth(140))
					})
					ui.Field("默认 Provider", func() {
						ui.TextInput(st.DefaultProvider).Placeholder("可选覆盖").Style(s.Width(280))
					})
					ui.Field("默认 Protocol", func() {
						ui.SelectNamed(st.DefaultProtocol, protocolOptions, protocolDisplayName)
					})
					ui.Field("默认 BaseURL", func() {
						ui.TextInput(st.DefaultBaseURL).Placeholder("可选覆盖").Style(s.Width(360))
					})
					ui.Field("默认凭证引用", func() {
						ui.TextInput(st.DefaultCredential).Placeholder("命名凭证名称").Style(s.Width(280))
					})
				})
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
					ui.PrimaryButton("保存默认设置").
						Disabled(st.DefaultsSaveDisabled).
						OnClick(st.SaveDefaults)
				})
			})

			// Models catalog table card
			ui.Column().Style(theme.Card, s.Width(s.Fill)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("模型目录 ([[models]])").Style(theme.Subtitle)
					ui.Row().Style(s.Gap(8)).Children(func() {
						ui.Button("在线发现模型").OnClick(st.OpenDiscoverDialog)
						ui.PrimaryButton("+ 添加模型").OnClick(st.OpenAddModelDialog)
					})
				})

				ui.Show(func() bool { return len(st.Models.Get()) == 0 }, func() {
					ui.Text("尚未在 config.toml 中配置自定义模型（默认使用内置目录）。").Style(theme.Muted)
				})

				ui.Table(rowsMemo.Get, func(r modelRow) string { return r.Key }, cols, func(r modelRow, col int) {
					key := r.Key
					get := func() config.ModelEntry {
						for _, m := range st.Models.Get() {
							if modelRowKey(m) == key {
								return m
							}
						}
						return r.Entry
					}
					switch col {
					case 0:
						ui.Text(func() string { return get().ID }).Style(s.SingleLine(true))
					case 1:
						ui.Text(func() string { return get().Label }).Style(s.SingleLine(true))
					case 2:
						ui.Text(func() string { return get().Provider }).Style(s.SingleLine(true))
					case 3:
						ui.Text(func() string { return get().Badge }).Style(theme.Muted)
					case 4:
						ui.Text(func() string {
							if rank := get().Rank; rank != 0 {
								return strconv.Itoa(rank)
							}
							return ""
						})
					case 5:
						ui.Text(func() string { return get().ThinkingLevel }).Style(theme.Muted)
					case 6:
						ui.Text(func() string { return get().ContextWindow.String() }).Style(theme.Muted)
					case 7:
						ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
							ui.Button("默认").OnClick(func() {
								if m, ok := findModel(key); ok {
									apply := func() { st.SetDefaultModel(m.ID, m.Provider) }
									if !st.Saving.Peek() && !st.RequestLeave(apply) {
										apply()
									}
								}
							})
							ui.Button("编辑").OnClick(func() {
								if m, ok := findModel(key); ok {
									st.OpenEditModelDialog(m)
								}
							})
							ui.Button("删除").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
								if m, ok := findModel(key); ok {
									st.DeleteModel(m.Provider, m.ID)
								}
							})
						})
					}
				}).Label("模型列表").Style(s.Width(s.Fill), s.Height(260))
			})
		})
	})
}
