// Package composer renders the redesigned 22pt rounded IME-safe multiline
// input card, image attachment strip & picker, honest tool-approval info
// popover, model/thinking selectors, run controls, and compact footer bar.
package composer

import (
	"fmt"
	"strings"
	"sync/atomic"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// Options configures optional host integrations for the composer view.
type Options struct {
	// PickDirectory opens a native directory chooser off the UI thread and
	// returns "" when canceled.
	PickDirectory func(title string) (string, error)
	// PickImages opens a native multi-file image chooser (PNG/JPEG/GIF) off the
	// UI thread and returns selected paths.
	PickImages func() ([]string, error)
	// OnManageModels opens Settings -> Models & Provider.
	OnManageModels func()
	// OnManageTrust opens Settings -> Directory Trust.
	OnManageTrust func()
}

// View renders the bottom composer card and compact footer status bar.
func View(composer *state.ComposerState, chat *state.ChatState) {
	ViewWithOptions(composer, chat, Options{})
}

// ViewWithOptions renders the bottom composer card with optional native file
// pickers and settings navigation hooks.
func ViewWithOptions(composer *state.ComposerState, chat *state.ChatState, opts Options) {
	c := ui.Current()
	composer.Bind(c)
	commandDialogs(composer)
	menu := newCompletionMenu(composer, chat)

	ui.Shortcut(ui.Cmd, ui.KeyPeriod, composer.AbortCurrent)

	var area *ui.TextAreaElement
	var unmounted atomic.Bool
	var pickingDir atomic.Bool
	var pickingImg atomic.Bool
	composer.ReminderOverlayOpen = func() bool {
		return len(menu.rows.Peek()) > 0 || pickingImg.Load() || pickingDir.Load() || c.FocusInOverlay()
	}
	composer.RegisterFocus(func() {
		if area != nil && area.Valid() {
			area.Focus()
		}
	}, func() (bool, bool) {
		if area == nil || !area.Valid() || !area.Focused() {
			return false, false
		}
		return true, area.Composing()
	})
	ui.OnCleanup(func() {
		unmounted.Store(true)
		composer.RegisterFocus(nil, nil)
		composer.ReminderOverlayOpen = nil
	})

	pickDraftDir := func() {
		if opts.PickDirectory == nil || !pickingDir.CompareAndSwap(false, true) {
			return
		}
		draftEpoch := composer.CaptureDraftEpoch()
		go func() {
			defer pickingDir.Store(false)
			dir, err := opts.PickDirectory("选择项目目录")
			if unmounted.Load() {
				return
			}
			c.Post(func() {
				if unmounted.Load() {
					return
				}
				if err != nil {
					if composer.IsDraftEpoch(draftEpoch) {
						msg := "选择目录失败：" + err.Error()
						composer.ErrorMsg.Set(msg)
						c.Toast(msg)
					}
					return
				}
				if dir != "" {
					composer.SetDraftCwdIfEpoch(draftEpoch, dir)
				}
			})
		}()
	}

	pickImages := func() {
		if opts.PickImages == nil || !pickingImg.CompareAndSwap(false, true) {
			return
		}
		imgTarget := composer.CaptureTarget()
		go func() {
			defer pickingImg.Store(false)
			paths, err := opts.PickImages()
			if unmounted.Load() {
				return
			}
			c.Post(func() {
				if unmounted.Load() {
					return
				}
				if err != nil {
					msg := "选择图片失败：" + err.Error()
					composer.ErrorMsg.Set(msg)
					c.Toast(msg)
					return
				}
				if len(paths) > 0 {
					composer.AddFilesToTarget(imgTarget, paths)
				}
			})
		}()
	}

	approvalInfoOpen := ui.NewSignal(false)
	dirInfoOpen := ui.NewSignal(false)
	winSize := c.Size()

	modelControlsDisabled := func() bool {
		return (chat.SessionID.Get() != "" && chat.Status.Get().State != runner.StateIdle) ||
			chat.BranchSwitching.Get() ||
			composer.ConfigPending.Get() ||
			composer.Submitting.Get()
	}
	payloadEmpty := func() bool {
		return strings.TrimSpace(composer.Draft.Get()) == "" && len(composer.Attachments.Get()) == 0 && len(composer.TerminalBlocks.Get()) == 0
	}
	sendDisabled := func() bool {
		return composer.Submitting.Get() || composer.ConfigPending.Get() || chat.BranchSwitching.Get() || payloadEmpty()
	}
	isNarrow := func() bool {
		w := winSize.Get().Width
		return w > 0 && w < 560
	}

	// Confirm target directory when missing or falling back to $HOME before first send.
	ui.DialogFor(composer.PendingDraftDirConfirm, func(prompt *state.DraftDirConfirmPrompt, panel ui.Element) {
		panel.Style(s.Width(480), s.MaxWidth(s.Percent(92)), s.Gap(14), s.Padding(20))
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(theme.IconAlertCircle).Style(s.Width(18), s.Height(18), s.TextColor(theme.Colors.StatusWarning))
			ui.Text("确认工作目录").Style(theme.TypeTitle)
		})
		ui.Text(prompt.Reason).Style(theme.Body)
		ui.Column().Style(s.Width(s.Fill), s.Padding(10, 12), s.Gap(4), s.Radius(theme.RadiusList), s.Background(theme.Colors.SurfaceGroup)).Children(func() {
			ui.Text("目标目录").Style(theme.TypeCaption)
			ui.Text(prompt.TargetDir).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
		})
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8), s.Wrap(true)).Children(func() {
			components.ActionButton("取消", components.VariantSecondary, func() {
				composer.PendingDraftDirConfirm.Set(nil)
			})
			if opts.PickDirectory != nil {
				components.ActionButton("选择其他目录…", components.VariantSecondary, func() {
					composer.PendingDraftDirConfirm.Set(nil)
					pickDraftDir()
				})
			}
			if prompt.IsFallback {
				components.ActionButton("在当前目录继续", components.VariantPrimary, func() {
					composer.ConfirmDraftDirAndSend()
				})
			}
		})
	})

	ui.Column().
		Style(s.NoShrink(true), s.Width(s.Fill), s.Align(s.Center), s.Padding(6, 24, 14, 24)).
		OnFileDrop(composer.AddFiles).
		Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingMaxWidth), s.Gap(6)).Children(func() {
				ui.Show(func() bool { return chat.Status.Get().HasReminders }, func() {
					ui.Text(func() string {
						if warning := chat.Status.Get().ReminderWarning; warning != "" {
							return warning
						}
						return "会话提醒将在空闲时自动运行，可能产生费用。重新加载、重建会话或退出会清除提醒。"
					}).Style(theme.BannerWarning, s.FontSize(13), s.TextColor(theme.Colors.StatusWarning), s.Width(s.Fill))
				})
				// Inline error banner
				ui.Show(func() bool { return composer.ErrorMsg.Get() != "" }, func() {
					ui.Row().Style(theme.BannerError, s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text(composer.ErrorMsg).Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusDanger), s.Grow(1), s.MinWidth(0))
						ui.ButtonBase().Label("关闭提示").Style(theme.IconBtn, s.Width(24), s.Height(24)).OnClick(func() {
							composer.ErrorMsg.Set("")
						}).Children(func() {
							ui.Icon(theme.IconClose).Style(s.Width(12), s.Height(12))
						})
					})
				})

				// Waiting-approval reminder strip
				ui.Show(func() bool { return chat.Status.Get().State == runner.StateAwaitingApproval }, func() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(2, 6), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Icon(theme.IconHand).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.StatusWarning))
							ui.Text(func() string {
								n := chat.Status.Get().PendingApprovals
								if n < 1 {
									n = 1
								}
								return fmt.Sprintf("等待你确认 %d 项操作", n)
							}).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusWarning))
						})
						ui.ButtonBase().
							Label("查看下一项").
							Style(s.TextColor(theme.Colors.StatusInfo), s.FontSize(12.5), s.FontWeight(s.Medium), s.Cursor(s.CursorPointer), theme.FocusRingStyle).
							OnClick(chat.RequestScrollToApproval).
							Children(func() {
								ui.Text("查看下一项").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusInfo))
							})
					})
				})

				menu.render()
				// Unified 22pt rounded composer card
				ui.Column().Style(
					s.Width(s.Fill),
					s.MinHeight(108),
					s.Padding(14, 16, 10, 18),
					s.Gap(8),
					s.Radius(theme.RadiusComposer),
					s.BorderWidth(1),
					s.BorderColor(theme.Colors.BorderSubtle),
					s.Background(theme.Colors.SurfaceCanvas),
					s.FocusWithin(s.BorderColor(theme.Colors.BorderControl)),
				).Children(func() {
					// Branch-edit mode banner when editing a historical user message.
					ui.Show(func() bool { return chat.EditingBranch.Get() != nil }, func() {
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(8, 10),
							s.Radius(theme.RadiusList),
							s.BorderWidth(1),
							s.BorderColor(theme.Colors.ActionPrimary),
							s.Background(theme.Colors.SurfaceGroup),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(8),
							s.Wrap(true),
						).Children(func() {
							ui.Text("正在从历史节点编辑新分支（原分支保留，原图需按需重新添加）").Style(s.FontSize(13), s.TextColor(theme.Colors.TextPrimary), s.Grow(1), s.MinWidth(0))
							ui.Checkbox(chat.EditWithSummary, "生成放弃分支摘要（调用当前模型）")
							components.ActionButton("取消编辑", components.VariantSecondary, func() {
								if !chat.BranchSwitching.Peek() {
									chat.CancelEditFrom()
								}
							})
						})
					})

					terminalBlocks(composer)
					// Image attachment preview strip
					ui.Show(func() bool { return len(composer.Attachments.Get()) > 0 }, func() {
						ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Wrap(true)).Children(func() {
							ui.For(composer.Attachments, func(a *state.ImageAttachment) string { return a.ID }, func(att *state.ImageAttachment) {
								ui.Row().
									Style(
										s.Padding(4, 6),
										s.Gap(6),
										s.Align(s.Center),
										s.Radius(theme.RadiusList),
										s.BorderWidth(1),
										s.BorderColor(theme.Colors.BorderSubtle),
										s.Background(theme.Colors.SurfaceGroup),
									).
									Children(func() {
										ui.Image(func() ui.ImageSource { return att.Preview }).
											Style(s.Width(52), s.Height(52), s.Radius(6))
										ui.Column().Style(s.Gap(2), s.MaxWidth(140)).Children(func() {
											ui.Text(att.Name).Style(s.FontSize(12), s.TextColor(theme.Colors.TextPrimary), s.SingleLine(true))
											ui.Text(state.FormatFileSize(att.SizeBytes)).Style(theme.TypeCaption)
										})
										components.IconButton(theme.IconClose, "移除附件 "+att.Name, func() {
											composer.RemoveAttachment(att.ID)
										})
									})
							})
						})
					})

					// Multiline IME-safe TextArea: chain OnTextKey/OnPaste BEFORE Label/Style.
					area = ui.TextArea(composer.Draft).
						Lines(1, 6).
						Placeholder(func() string {
							switch chat.Status.Get().State {
							case runner.StateRunning, runner.StateAwaitingApproval:
								return "补充指令，或排队发送下一条消息…"
							case runner.StateCompacting:
								return "压缩中，可继续撰写草稿…"
							default:
								return "描述任务，输入 / 选择命令或 @ 引用文件…"
							}
						}).
						OnTextKey(func(k ui.TextKey) bool {
							if area != nil && area.Composing() {
								return false
							}
							if menu.key(k) {
								return true
							}
							if k.Key != ui.KeyEnter || k.Mods == ui.Shift {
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
					menu.area = area
					area.Label("Message composer").Style(s.Width(s.Fill), s.MinHeight(42), s.MaxHeight(160), s.BorderWidth(0), s.Background(theme.Colors.SurfaceCanvas), theme.TypeInput)

					// Inner bottom tool row (left: add image + tool approval info; right: model, thinking, primary action)
					ui.Row().Style(s.Width(s.Fill), s.MinHeight(34), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Wrap(true)).Children(func() {
						// Left tools
						ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
							ui.ButtonBase().
								Label("添加图片").
								Tooltip("添加图片（支持选择、粘贴 PNG 或拖入图片）").
								Style(theme.IconBtn, s.Width(32), s.Height(32)).
								Disabled(func() bool { return opts.PickImages == nil }).
								OnClick(pickImages).
								Children(func() {
									ui.Icon(theme.IconPlus).Style(s.Width(17), s.Height(17))
								})

							// Honest "工具审批" info entry (NO dropdown chevron per UX-SPEC §4)
							approvalBtn := ui.ButtonBase().
								Label("工具审批").
								Tooltip("查看工具审批与权限说明").
								Style(theme.BtnGhost, s.MinHeight(30), s.Padding(0, 8), s.Gap(6)).
								OnClick(func() {
									approvalInfoOpen.Update(func(v bool) bool { return !v })
								}).
								Children(func() {
									ui.Icon(theme.IconShield).Style(s.Width(15), s.Height(15))
									ui.Show(func() bool { return !isNarrow() }, func() {
										ui.Text("工具审批").Style(s.FontSize(13), s.FontWeight(s.Medium), s.NoWrap(true))
									})
								})

							ui.Popover(approvalBtn, approvalInfoOpen, func(panel ui.Element) {
								panel.Style(s.Width(320), s.Padding(14), s.Gap(10), s.Radius(theme.RadiusResult), theme.OverlayPanelStyle)
								ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
									ui.Icon(theme.IconShield).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.TextSecondary))
									ui.Text("工具审批说明").Style(theme.TypeLabel)
								})
								ui.Text("受控工具执行前会请求你的确认。当前无全局免审批模式切换；“允许本会话”仅在当前运行实例内有效，“信任此目录”可在设置中随时撤销。").Style(theme.TypeCaption)
								ui.Show(func() bool {
									return chat.Cwd.Get() != "" || composer.DraftCwd.Get() != ""
								}, func() {
									ui.Column().Style(s.Padding(8, 10), s.Radius(theme.RadiusList), s.Background(theme.Colors.SurfaceGroup), s.Gap(2)).Children(func() {
										ui.Text("当前目录").Style(theme.TypeCaption)
										ui.Text(func() string {
											if cwd := chat.Cwd.Get(); cwd != "" {
												return cwd
											}
											return composer.DraftCwd.Get()
										}).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
									})
								})
								if opts.OnManageTrust != nil {
									components.ActionButton("管理目录信任…", components.VariantSecondary, func() {
										approvalInfoOpen.Set(false)
										opts.OnManageTrust()
									})
								}
							})
						})

						// Right controls: model, thinking, and primary/run actions
						ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
							ui.DynamicOn(func() bool {
								return len(composer.AvailableModels.Get()) > 10
							}, func(useCombobox bool) {
								if useCombobox {
									ui.Combobox(composer.SelectedModel, composer.ModelOptionLabels.Get).
										Label("选择模型").
										OnChange(composer.ApplySelectedModel).
										Disabled(modelControlsDisabled).
										Style(s.MinWidth(130), s.MaxWidth(210))
									return
								}
								ui.Select(composer.SelectedModel, composer.ModelOptionLabels.Get).
									Label("选择模型").
									OnChange(composer.ApplySelectedModel).
									Disabled(modelControlsDisabled).
									Style(s.MinWidth(120), s.MaxWidth(200))
							})

							ui.Show(func() bool { return !isNarrow() }, func() {
								ui.Select(composer.SelectedThinking, state.ThinkingLevels).
									Label("思考等级").
									OnChange(composer.ApplySelectedThinking).
									Disabled(modelControlsDisabled).
									Style(s.MinWidth(82))
							})

							ui.DynamicOn(func() runner.RunState {
								return chat.Status.Get().State
							}, func(st runner.RunState) {
								switch st {
								case runner.StateRunning, runner.StateAwaitingApproval:
									ui.Show(func() bool { return chat.Queue.Get().SteerCount > 0 }, func() {
										ui.Row().Style(s.Padding(2, 6), s.Radius(theme.RadiusPill), s.Background(theme.Colors.SurfaceSelected)).Children(func() {
											ui.Text(func() string {
												return fmt.Sprintf("Steer: %d", chat.Queue.Get().SteerCount)
											}).Style(s.FontSize(11.5), s.FontWeight(s.Medium), theme.TabularNums)
										})
									})
									ui.Show(func() bool { return chat.Queue.Get().FollowUpCount > 0 }, func() {
										ui.Row().Style(s.Padding(2, 6), s.Radius(theme.RadiusPill), s.Background(theme.Colors.SurfaceSelected)).Children(func() {
											ui.Text(func() string {
												return fmt.Sprintf("Follow-up: %d", chat.Queue.Get().FollowUpCount)
											}).Style(s.FontSize(11.5), s.FontWeight(s.Medium), theme.TabularNums)
										})
									})
									ui.ButtonBase().
										Label("插队引导").
										Tooltip("⌥Return 插队引导当前任务").
										Style(theme.BtnGhost, s.MinHeight(32), s.Padding(0, 8)).
										Disabled(func() bool { return composer.Submitting.Get() || composer.ConfigPending.Get() || payloadEmpty() }).
										OnClick(composer.SubmitSteer).
										Children(func() {
											ui.Text("插队引导").Style(s.FontSize(13), s.FontWeight(s.Medium), s.NoWrap(true))
										})
									ui.ButtonBase().
										Label("排队续发").
										Tooltip("Return 在本轮结束后排队续发").
										Style(theme.BtnSecondary, s.MinHeight(32), s.Padding(0, 12)).
										Disabled(func() bool { return composer.Submitting.Get() || composer.ConfigPending.Get() || payloadEmpty() }).
										OnClick(composer.SubmitFollowUp).
										Children(func() {
											ui.Text("排队续发").Style(s.FontSize(13), s.FontWeight(s.Medium), s.NoWrap(true))
										})
									// Circular dark stop button (distinct from red delete actions)
									ui.ButtonBase().
										Label("中止").
										Tooltip("⌘. 中止当前运行").
										Style(
											s.Width(34), s.Height(34),
											s.Radius(theme.RadiusPill),
											s.Background(theme.Colors.TextPrimary),
											s.TextColor(theme.Colors.SurfaceCanvas),
											s.Align(s.Center), s.Justify(s.Center),
											s.Cursor(s.CursorPointer),
											s.NoShrink(true),
											theme.FocusRingStyle,
										).
										OnClick(composer.AbortCurrent).
										Children(func() {
											ui.Icon(theme.IconStop).Style(s.Width(13), s.Height(13))
										})

								case runner.StateCompacting:
									ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Padding(0, 6)).Children(func() {
										ui.Spinner().Label("压缩中")
										ui.Text("压缩中").Style(theme.TypeMeta)
									})

								default:
									ui.ButtonBase().
										Label(func() string {
											if chat.EditingBranch.Get() != nil {
												return "发送新分支"
											}
											return "发送"
										}).
										Tooltip(func() string {
											if chat.EditingBranch.Get() != nil {
												return "发送新分支（保留原分支）"
											}
											return "发送（Return）"
										}).
										Disabled(sendDisabled).
										Style(
											s.Width(34), s.Height(34),
											s.Radius(theme.RadiusPill),
											s.Align(s.Center), s.Justify(s.Center),
											s.NoShrink(true),
											s.Cursor(s.CursorPointer),
											s.Background(theme.Colors.ActionPrimary),
											s.TextColor(theme.Colors.ActionOnPrimary),
											s.Hover(s.Background(theme.Colors.ActionHover)),
											s.Pressed(s.Background(theme.Colors.ActionPressed)),
											s.Disabled(s.Background(theme.Colors.SurfaceSelected), s.TextColor(theme.Colors.TextMuted), s.Cursor(s.CursorDefault)),
											theme.FocusRingStyle,
											theme.HoverTransition,
										).
										OnClick(composer.SubmitSend).
										Children(func() {
											ui.Icon(theme.IconArrowUp).Style(s.Width(17), s.Height(17))
										})
								}
							})
						})
					})
				})

				// Below-card status row (left: working directory; right: compact context + optional cost)
				ui.Row().Style(s.Width(s.Fill), s.Padding(0, 8), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					// Working directory indicator (draft: switchable; active: read-only info popover)
					ui.Show(func() bool { return chat.SessionID.Get() == "" }, func() {
						ui.ButtonBase().
							Label("切换目录…").
							Tooltip("选择或切换新会话的工作目录").
							Style(s.Gap(5), s.Align(s.Center), s.MinWidth(0), s.TextColor(theme.Colors.TextMuted), s.Cursor(s.CursorPointer), theme.FocusRingStyle).
							Disabled(func() bool { return composer.Submitting.Get() || opts.PickDirectory == nil }).
							OnClick(pickDraftDir).
							Children(func() {
								ui.Icon(theme.IconFolder).Style(s.Width(13), s.Height(13), s.NoShrink(true))
								ui.Text(func() string {
									if cwd := composer.DraftCwd.Get(); cwd != "" {
										return state.ShortenPath(cwd)
									}
									return "选择项目目录…"
								}).Style(theme.TypeCaption, s.SingleLine(true), s.MinWidth(0))
								ui.Icon(theme.IconChevronDown).Style(s.Width(12), s.Height(12), s.NoShrink(true))
							})
					}, func() {
						dirBtn := ui.ButtonBase().
							Label("查看工作目录").
							Tooltip("查看并复制完整工作目录").
							Style(s.Gap(5), s.Align(s.Center), s.MinWidth(0), s.TextColor(theme.Colors.TextMuted), s.Cursor(s.CursorPointer), theme.FocusRingStyle).
							OnClick(func() {
								dirInfoOpen.Update(func(v bool) bool { return !v })
							}).
							Children(func() {
								ui.Icon(theme.IconFolder).Style(s.Width(13), s.Height(13), s.NoShrink(true))
								ui.Text(func() string {
									return state.ShortenPath(chat.Cwd.Get())
								}).Style(theme.TypeCaption, s.SingleLine(true), s.MinWidth(0))
							})

						ui.Popover(dirBtn, dirInfoOpen, func(panel ui.Element) {
							panel.Style(s.Width(320), s.Padding(12), s.Gap(8), s.Radius(theme.RadiusResult), theme.OverlayPanelStyle)
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
								ui.Text("当前会话工作目录").Style(theme.TypeLabel)
								components.CopyButton("复制目录路径", func() string { return chat.Cwd.Peek() })
								ui.Button("在 Finder 中显示").OnClick(func() { components.RevealDirectory(c, chat.Cwd.Peek()) })
							})
							ui.Text(func() string { return chat.Cwd.Get() }).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
							ui.Text("已建会话的工作目录不可静默修改；如需切换目录，请从消息菜单分叉到新目录。").Style(theme.TypeCaption)
						})
					})

					// Compact usage & optional known cost
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
						ui.Text(func() string {
							text, _ := state.FormatContextCompact(chat.Usage.Get())
							return text
						}).Style(s.FontSize(12), theme.TabularNums, s.Dynamic(func() s.Attr {
							_, level := state.FormatContextCompact(chat.Usage.Get())
							switch level {
							case state.UsageDanger:
								return s.TextColor(theme.Colors.StatusDanger)
							case state.UsageWarning:
								return s.TextColor(theme.Colors.StatusWarning)
							default:
								return s.TextColor(theme.Colors.TextMuted)
							}
						}))
						ui.Show(func() bool {
							return !isNarrow() && state.FormatCostDisplay(chat.Usage.Get().TotalCostUSD) != ""
						}, func() {
							ui.Text("·").Style(theme.TypeCaption)
							ui.Text(func() string {
								return state.FormatCostDisplay(chat.Usage.Get().TotalCostUSD)
							}).Style(theme.TypeCaption, theme.TabularNums)
						})
					})
				})
			})
		})
}
