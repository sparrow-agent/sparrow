package settings

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

func credModeLabel(m string) string {
	switch state.CredInputMode(m) {
	case state.CredModeEnv:
		return "环境变量 (env:)"
	case state.CredModeCommand:
		return "外部命令 (!cmd)"
	default:
		return "密钥原文"
	}
}

func renderCredentialsTab(st *state.SettingsState) {
	clearConfirmOpen := ui.NewSignal(false)

	// Guarantee SecretInput is wiped whenever the credential modal is dismissed
	// (including Escape key or clicking outside).
	var lastDraft *state.CredentialDraft
	ui.Watch(st.CredModal.Get, func(cur, _ *state.CredentialDraft) {
		if lastDraft != nil && lastDraft != cur && lastDraft.SecretInput != nil {
			lastDraft.SecretInput.Set("")
		}
		lastDraft = cur
	})

	ui.AlertDialog(
		clearConfirmOpen,
		"移除顶层内联 api_key？",
		"移除前请确保已配置对应的命名凭证或环境变量。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认移除",
			Destructive: true,
			OnClick:     st.ClearInlineAPIKey,
		},
	)

	// Add/Update Credential Dialog
	ui.DialogFor(st.CredModal, func(draft *state.CredentialDraft, panel ui.Element) {
		panel.Style(s.Width(480), s.MaxWidth(s.Percent(96)), s.Gap(12))
		title := "添加命名凭证"
		if draft.BindProvider != "" {
			title = "绑定 Provider 凭证（" + draft.BindProvider + "）"
		} else if draft.IsEdit {
			title = "更新凭证"
		}
		modeStr := ui.NewSignal(string(draft.Mode.Peek()))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text(title).Style(theme.Subtitle)
			ui.Button("关闭").OnClick(st.CloseCredentialModal)
		})

		ui.Form(func() {
			ui.Field("名称", func() {
				ui.TextInput(draft.Name).
					Disabled(draft.IsEdit).
					Placeholder("例如：openai_key").
					Style(s.Width(s.Fill))
			})
			ui.Field("录入模式", func() {
				ui.SelectNamed(
					modeStr,
					[]string{string(state.CredModeLiteral), string(state.CredModeEnv), string(state.CredModeCommand)},
					credModeLabel,
				).OnChange(func() {
					// Always wipe sensitive input BEFORE changing mode/mask so a literal
					// secret can never be exposed as plaintext in env: or !cmd mode.
					draft.SecretInput.Set("")
					m := state.CredInputMode(modeStr.Peek())
					draft.Mode.Set(m)
					draft.MaskSecret.Set(m == state.CredModeLiteral)
				})
			})
			ui.Field("凭证内容", func() {
				ui.TextInput(draft.SecretInput).
					Password(func() bool {
						return draft.Mode.Get() == state.CredModeLiteral && draft.MaskSecret.Get()
					}).
					Placeholder("密钥、ENV_VAR 或 !command args...").
					Style(s.Width(s.Fill))
			})
		})

		ui.Show(func() bool { return draft.Mode.Get() == state.CredModeLiteral }, func() {
			showPlain := ui.NewSignal(!draft.MaskSecret.Peek())
			ui.Checkbox(showPlain, "临时显示输入字符").OnChange(func() {
				draft.MaskSecret.Set(!showPlain.Peek())
			})
		})

		if draft.BindProvider != "" {
			ui.Text("保存后将自动绑定到 Provider " + draft.BindProvider + "（不覆写其他 Provider 或已有自定义凭证的模型）。").Style(theme.Muted)
		}
		ui.Text("密钥仅写入 ~/.sparrow/.credentials.yaml（权限 0600），界面永不回显明文。").Style(theme.Muted)

		ui.Show(func() bool { return draft.ErrorMsg.Get() != "" }, func() {
			ui.Text(draft.ErrorMsg).Style(s.FontSize(12), s.TextColor(theme.Colors.StatusDanger))
		})

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(st.CloseCredentialModal)
			ui.PrimaryButton("保存凭证").
				Disabled(st.Saving.Get).
				OnClick(st.SaveCredential)
		})
	})

	providerCols := []ui.TableColumn{
		{Title: "Provider", Width: 120},
		{Title: "环境变量", Width: 160},
		{Title: "状态", Width: 80},
		{Title: "来源", Width: 90},
		{Title: "脱敏摘要", Width: 120},
		{Title: "告警", Width: 150},
		{Title: "操作", Width: 90, Fixed: true},
	}
	namedCols := []ui.TableColumn{
		{Title: "名称", Width: 160},
		{Title: "来源", Width: 90},
		{Title: "脱敏摘要", Width: 150},
		{Title: "告警", Width: 180},
		{Title: "操作", Width: 130, Fixed: true},
	}

	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(4, 0, 16, 0)).Children(func() {
			// Retry Provider binding only (without re-entering the saved secret)
			ui.Show(func() bool { return st.PendingBindRetry.Get() != nil }, func() {
				ui.Row().Style(theme.BannerWarning, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
					ui.Text(func() string {
						if p := st.PendingBindRetry.Get(); p != nil {
							return "凭证“" + p.CredName + "”已保存，但绑定到 Provider " + p.Provider + " 失败。"
						}
						return ""
					}).Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusWarning), s.Grow(1), s.MinWidth(0))
					ui.Row().Style(s.Gap(6), s.NoShrink(true)).Children(func() {
						ui.Button("重试绑定").
							Disabled(st.Saving.Get).
							OnClick(st.RetryBindProviderCredential)
						ui.Button("忽略").OnClick(func() {
							st.PendingBindRetry.Set(nil)
						})
					})
				})
			})

			// Legacy inline api_key migration banner
			ui.Show(func() bool { return st.CredOverview.Get().HasInlineAPIKey }, func() {
				ui.Row().Style(theme.BannerWarning, s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("检测到 config.toml 中存在顶层明文 api_key（界面不回显），建议迁移至命名凭证。").
						Style(s.FontSize(12), s.TextColor(theme.Colors.StatusWarning), s.Grow(1), s.MinWidth(0))
					ui.Button("移除内联 api_key").
						Style(s.TextColor(theme.Colors.StatusDanger), s.NoShrink(true)).
						OnClick(func() {
							clearConfirmOpen.Set(true)
						})
				})
			})

			// Provider readiness table
			ui.Column().Style(theme.Card, s.Width(s.Fill)).Children(func() {
				ui.Text("Provider 就绪状态").Style(theme.Subtitle)
				ui.Table(func() []config.ProviderCredentialStatus {
					return st.CredOverview.Get().Providers
				}, func(p config.ProviderCredentialStatus) string {
					return p.Provider
				}, providerCols, func(p config.ProviderCredentialStatus, col int) {
					prov := p.Provider
					get := func() config.ProviderCredentialStatus {
						for _, cur := range st.CredOverview.Get().Providers {
							if cur.Provider == prov {
								return cur
							}
						}
						return p
					}
					switch col {
					case 0:
						ui.Text(prov).Style(s.SingleLine(true))
					case 1:
						ui.Text(func() string { return strings.Join(get().EnvVars, ", ") }).Style(theme.Muted, s.SingleLine(true))
					case 2:
						ui.Text(func() string {
							cur := get()
							if cur.NotNeeded {
								return "无需凭证"
							}
							if cur.Configured {
								return "已配置"
							}
							return "未配置"
						}).Style(s.FontSize(12), s.Dynamic(func() s.Attr {
							cur := get()
							if cur.Configured || cur.NotNeeded {
								return s.TextColor(s.Palette.Success)
							}
							return s.TextColor(s.Palette.Warning)
						}))
					case 3:
						ui.Text(func() string { return string(get().Source) }).Style(theme.Muted)
					case 4:
						ui.Text(func() string { return get().MaskedKey }).Style(theme.Mono, s.SingleLine(true))
					case 5:
						ui.Text(func() string { return get().Warning }).Style(s.FontSize(11), s.TextColor(s.Palette.Warning), s.SingleLine(true))
					case 6:
						ui.Button("配置").OnClick(func() {
							st.OpenBindProviderCredentialDialog(prov)
						})
					}
				}).Label("Provider 凭证状态").Style(s.Width(s.Fill), s.Height(240))
			})

			// Named credentials table
			ui.Column().Style(theme.Card, s.Width(s.Fill)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("命名凭证").Style(theme.Subtitle)
					ui.PrimaryButton("+ 添加命名凭证").OnClick(func() {
						st.OpenAddCredentialDialog("", false)
					})
				})

				ui.Show(func() bool { return len(st.CredOverview.Get().Named) == 0 }, func() {
					ui.Text("暂无命名凭证。").Style(theme.Muted)
				})

				ui.Table(func() []config.CredentialStatus {
					return st.CredOverview.Get().Named
				}, func(c config.CredentialStatus) string {
					return c.Name
				}, namedCols, func(c config.CredentialStatus, col int) {
					name := c.Name
					get := func() config.CredentialStatus {
						for _, cur := range st.CredOverview.Get().Named {
							if cur.Name == name {
								return cur
							}
						}
						return c
					}
					switch col {
					case 0:
						ui.Text(name).Style(s.SingleLine(true))
					case 1:
						ui.Text(func() string { return string(get().Source) }).Style(theme.Muted)
					case 2:
						ui.Text(func() string { return get().MaskedKey }).Style(theme.Mono, s.SingleLine(true))
					case 3:
						ui.Text(func() string { return get().Warning }).Style(s.FontSize(11), s.TextColor(s.Palette.Warning), s.SingleLine(true))
					case 4:
						ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
							ui.Button("更新").OnClick(func() {
								st.OpenAddCredentialDialog(name, true)
							})
							ui.Button("删除").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
								st.DeleteCredential(name)
							})
						})
					}
				}).Label("命名凭证列表").Style(s.Width(s.Fill), s.Height(220))
			})
		})
	})
}
