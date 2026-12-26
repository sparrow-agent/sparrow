// Package composer renders the IME-safe multiline input area, image
// attachment strip, run controls, model/thinking selectors, and live usage bar.
package composer

import (
	"fmt"
	"strings"
	"sync/atomic"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// Options configures optional host integrations for the composer view.
type Options struct {
	// PickDirectory opens a native directory chooser off the UI thread and
	// returns "" when canceled.
	PickDirectory func(title string) (string, error)
}

// View renders the bottom composer card and live usage status bar.
func View(composer *state.ComposerState, chat *state.ChatState) {
	ViewWithOptions(composer, chat, Options{})
}

// ViewWithOptions renders the bottom composer card with optional draft-mode
// directory picking support.
func ViewWithOptions(composer *state.ComposerState, chat *state.ChatState, opts Options) {
	c := ui.Current()
	composer.Bind(c)

	ui.Shortcut(ui.Cmd, ui.KeyPeriod, composer.AbortCurrent)

	var area *ui.TextAreaElement
	var unmounted atomic.Bool
	var picking atomic.Bool
	composer.RegisterFocus(func() {
		if area != nil && area.Valid() {
			area.Focus()
		}
	})
	ui.OnCleanup(func() {
		unmounted.Store(true)
		composer.RegisterFocus(nil)
	})

	pickDraftDir := func() {
		if opts.PickDirectory == nil || !picking.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer picking.Store(false)
			dir, err := opts.PickDirectory("选择项目目录")
			if unmounted.Load() {
				return
			}
			c.Post(func() {
				if unmounted.Load() {
					return
				}
				if err != nil {
					msg := "选择目录失败：" + err.Error()
					composer.ErrorMsg.Set(msg)
					c.Toast(msg)
					return
				}
				if dir != "" {
					composer.SetDraftCwd(dir)
				}
			})
		}()
	}

	modelControlsDisabled := func() bool {
		return (chat.SessionID.Get() != "" && chat.Status.Get().State != runner.StateIdle) ||
			chat.BranchSwitching.Get() ||
			composer.ConfigPending.Get() ||
			composer.Submitting.Get()
	}
	compactDisabled := func() bool {
		return chat.SessionID.Get() == "" ||
			chat.Status.Get().State != runner.StateIdle ||
			chat.BranchSwitching.Get() ||
			composer.ConfigPending.Get() ||
			composer.Submitting.Get()
	}
	payloadEmpty := func() bool {
		return strings.TrimSpace(composer.Draft.Get()) == "" && len(composer.Attachments.Get()) == 0
	}
	sendDisabled := func() bool {
		return composer.Submitting.Get() || composer.ConfigPending.Get() || chat.BranchSwitching.Get() || payloadEmpty()
	}

	ui.Column().
		Style(s.NoShrink(true), s.Width(s.Fill), s.Padding(8, 16, 12, 16), s.Gap(6)).
		OnFileDrop(composer.AddFiles).
		Children(func() {
			// Inline error banner
			ui.Show(func() bool { return composer.ErrorMsg.Get() != "" }, func() {
				ui.Row().Style(theme.BannerError, s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text(composer.ErrorMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.Grow(1), s.MinWidth(0))
					ui.Button("×").Label("关闭提示").OnClick(func() {
						composer.ErrorMsg.Set("")
					})
				})
			})

			ui.Column().Style(theme.ComposerCard).Children(func() {
				// Branch-edit mode banner when editing a historical user message.
				ui.Show(func() bool { return chat.EditingBranch.Get() != nil }, func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(6, 10),
						s.Radius(6),
						s.BorderWidth(1),
						s.BorderColor(s.Palette.Accent),
						s.Background(s.Palette.Background),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(8),
						s.Wrap(true),
					).Children(func() {
						ui.Text("正在从历史节点编辑新分支（提交将保留原分支）").Style(theme.Body, s.Grow(1), s.MinWidth(0))
						ui.Checkbox(chat.EditWithSummary, "生成放弃分支摘要")
						ui.Button("取消").
							Disabled(chat.BranchSwitching.Get).
							OnClick(chat.CancelEditFrom)
					})
				})

				// Draft-mode target directory indicator (cold launch with no open session).
				ui.Show(func() bool { return chat.SessionID.Get() == "" }, func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
						ui.Text(func() string {
							if cwd := composer.DraftCwd.Get(); cwd != "" {
								return "目标目录：" + state.ShortenPath(cwd)
							}
							return "目标目录：未选择"
						}).Style(theme.Muted, s.SingleLine(true), s.Grow(1), s.MinWidth(0))
						if opts.PickDirectory != nil {
							ui.Button("切换目录…").
								Style(s.NoShrink(true)).
								Disabled(func() bool { return composer.Submitting.Get() }).
								OnClick(pickDraftDir)
						}
					})
				})

				// Image attachment preview strip
				ui.Show(func() bool { return len(composer.Attachments.Get()) > 0 }, func() {
					ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Wrap(true)).Children(func() {
						ui.For(composer.Attachments, func(a *state.ImageAttachment) string { return a.ID }, func(att *state.ImageAttachment) {
							ui.Row().
								Style(
									s.Padding(4, 6),
									s.Gap(6),
									s.Align(s.Center),
									s.Radius(6),
									s.BorderWidth(1),
									s.BorderColor(s.Palette.Border),
									s.Background(s.Palette.Background),
								).
								Children(func() {
									ui.Image(func() ui.ImageSource { return att.Preview }).
										Style(s.Width(56), s.Height(56), s.Radius(4))
									ui.Column().Style(s.Gap(2), s.MaxWidth(140)).Children(func() {
										ui.Text(att.Name).Style(s.FontSize(11), s.TextColor(s.Palette.Text), s.NoWrap(true), s.MaxLines(1))
										ui.Text(state.FormatFileSize(att.SizeBytes)).Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
									})
									ui.Button("×").
										Label("移除附件 " + att.Name).
										OnClick(func() {
											composer.RemoveAttachment(att.ID)
										})
								})
						})
					})
				})

				// Multiline IME-safe TextArea: chain OnTextKey/OnPaste BEFORE Label/Style.
				area = ui.TextArea(composer.Draft).
					Lines(2, 6).
					Placeholder("输入任务指令…（Enter 发送，Shift+Enter 换行，运行中 Alt+Enter 插队引导）").
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key != ui.KeyEnter {
							return false
						}
						// Shift+Enter inserts newline via default TextArea behavior.
						if k.Mods == ui.Shift {
							return false
						}
						// Never intercept while IME is composing.
						if area != nil && area.Composing() {
							return false
						}
						if composer.ConfigPending.Peek() {
							return true
						}
						st := chat.Status.Peek().State
						isRunning := st == runner.StateRunning || st == runner.StateAwaitingApproval
						switch k.Mods {
						case 0:
							if st == runner.StateCompacting {
								return true
							}
							if isRunning {
								composer.SubmitFollowUp()
							} else {
								composer.SubmitSend()
							}
							return true
						case ui.Alt:
							if isRunning {
								composer.SubmitSteer()
								return true
							}
						}
						return false
					}).
					OnPaste(func(text string) bool {
						if text != "" {
							return false
						}
						cb := c.Clipboard()
						if b, err := cb.Data(transfer.PNG).Read(transfer.PNG); err == nil && len(b) > 0 {
							composer.AddImageBytes("clipboard.png", "image/png", b)
							return true
						}
						return false
					})
				area.Label("Message composer").Style(s.Width(s.Fill), s.MinHeight(56), s.MaxHeight(160))

				// Action row
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.End), s.Gap(8)).Children(func() {
					ui.DynamicOn(func() runner.RunState {
						return chat.Status.Get().State
					}, func(st runner.RunState) {
						switch st {
						case runner.StateRunning, runner.StateAwaitingApproval:
							ui.Show(func() bool { return chat.Queue.Get().SteerCount > 0 }, func() {
								ui.Badge(func() string {
									return fmt.Sprintf("Steer: %d", chat.Queue.Get().SteerCount)
								})
							})
							ui.Show(func() bool { return chat.Queue.Get().FollowUpCount > 0 }, func() {
								ui.Badge(func() string {
									return fmt.Sprintf("Follow-up: %d", chat.Queue.Get().FollowUpCount)
								})
							})
							ui.Button("插队引导").
								Disabled(func() bool { return composer.Submitting.Get() || composer.ConfigPending.Get() || payloadEmpty() }).
								OnClick(composer.SubmitSteer)
							ui.PrimaryButton("排队续发").
								Disabled(func() bool { return composer.Submitting.Get() || composer.ConfigPending.Get() || payloadEmpty() }).
								OnClick(composer.SubmitFollowUp)
							ui.Button("中止").
								Style(s.TextColor(s.Palette.Danger)).
								OnClick(composer.AbortCurrent)
						case runner.StateCompacting:
							ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
								ui.Spinner().Label("压缩中")
								ui.Text("压缩中…").Style(theme.Muted)
							})
						default:
							ui.PrimaryButton(func() string {
								if chat.EditingBranch.Get() != nil {
									return "发送新分支"
								}
								return "发送"
							}).
								Disabled(sendDisabled).
								OnClick(composer.SubmitSend)
						}
					})
				})
			})

			// Bottom control & live usage status bar
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Wrap(true)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.DynamicOn(func() bool {
						return len(composer.AvailableModels.Get()) > 10
					}, func(useCombobox bool) {
						if useCombobox {
							ui.Combobox(composer.SelectedModel, composer.ModelOptionLabels.Get).
								Label("选择模型").
								OnChange(composer.ApplySelectedModel).
								Disabled(modelControlsDisabled).
								Style(s.MinWidth(180), s.MaxWidth(280))
							return
						}
						ui.Select(composer.SelectedModel, composer.ModelOptionLabels.Get).
							Label("选择模型").
							OnChange(composer.ApplySelectedModel).
							Disabled(modelControlsDisabled).
							Style(s.MinWidth(160), s.MaxWidth(260))
					})

					ui.Select(composer.SelectedThinking, state.ThinkingLevels).
						Label("思考等级").
						OnChange(composer.ApplySelectedThinking).
						Disabled(modelControlsDisabled).
						Style(s.MinWidth(96))

					ui.Button("Compact").
						Disabled(compactDisabled).
						OnClick(composer.TriggerCompact)
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text(func() string {
						text, _ := state.FormatContextUsage(chat.Usage.Get())
						return text
					}).Style(s.FontSize(12), s.Dynamic(func() s.Attr {
						_, level := state.FormatContextUsage(chat.Usage.Get())
						switch level {
						case state.UsageDanger:
							return s.TextColor(s.Palette.Danger)
						case state.UsageWarning:
							return s.TextColor(s.Palette.Warning)
						default:
							return s.TextColor(s.Palette.TextMuted)
						}
					}))
					ui.Text("·").Style(theme.Muted)
					ui.Text(func() string {
						return state.FormatCacheHit(chat.Usage.Get())
					}).Style(theme.Muted)
					ui.Text("·").Style(theme.Muted)
					ui.Text(func() string {
						return state.FormatCostUSD(chat.Usage.Get().TotalCostUSD)
					}).Style(theme.Muted)
				})
			})
		})
}
