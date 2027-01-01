// Package chat implements the virtualized main conversation view with the
// unified 46pt top bar, centered 736pt reading column, and new-session hero.
package chat

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// Options configures optional host integrations for the chat view.
type Options struct {
	OnReview           func(*state.TimelineRow, func())
	TerminalButton     func()
	OnFiles            func()
	RegisterFilesFocus func(func())
	SaveFile           func(mygo.SaveDialogOptions) (string, error)
	MarkdownOptions    *markdown.Options
	KeepAliveOnUnmount bool

	// Batch 2 shell chrome & new-session hero hooks.
	SidebarHidden     func() bool
	OnToggleSidebar   func()
	PendingCount      func() int
	OnOpenPending     func()
	InspectorOpen     func() bool
	OnToggleInspector func()
	TreeOpenSignal    *ui.Signal[bool]
	ExportOpenSignal  *ui.Signal[bool]
	ComposerState     *state.ComposerState
	PickDirectory     func(title string) (string, error)
	OnOpenSettings    func()
}

// NewMarkdownOptions returns the shared markdown.Options applying Sparrow's
// DESIGN-SYSTEM.md typography and syntax colors while restricting external links
// to http, https, and mailto.
func NewMarkdownOptions() *markdown.Options {
	cc := markdown.DefaultCodeColors()
	cc.Text = theme.Colors.TextPrimary
	cc.Tokens[syntax.TokenKeyword].Color = theme.Colors.CodeKeyword
	cc.Tokens[syntax.TokenOperator].Color = theme.Colors.CodeKeyword
	cc.Tokens[syntax.TokenNumber].Color = theme.Colors.CodeNumber
	cc.Tokens[syntax.TokenConstant].Color = theme.Colors.CodeNumber
	cc.Tokens[syntax.TokenString].Color = theme.Colors.StatusSuccess
	cc.Tokens[syntax.TokenFunction].Color = theme.Colors.StatusInfo
	cc.Tokens[syntax.TokenComment].Color = theme.Colors.TextMuted

	mdTheme := &markdown.Theme{
		FontSize:            15.5,
		LineHeight:          float32(25) / 15.5,
		CodeSize:            float32(14) / 15.5,
		CodeLineHeight:      float32(24) / 14,
		Text:                theme.Colors.TextPrimary,
		Muted:               theme.Colors.TextMuted,
		Link:                theme.Colors.StatusInfo,
		LinkUnderline:       true,
		Code:                theme.Colors.TextPrimary,
		CodeBackground:      theme.Colors.SurfaceGroup,
		CodeBlockBackground: theme.Colors.SurfaceGroup,
		CodeBlockBorder:     theme.Colors.BorderSubtle,
		CodeBlockRadius:     theme.RadiusCode,
		CodeColors:          cc,
	}

	return &markdown.Options{
		Theme:              mdTheme,
		PreserveLineBreaks: true,
		OnLink:             components.BlockLink,
		CodeBlock: func(b *markdown.CodeBlockView) {
			markdown.DefaultCodeBlock(b)
		},
	}
}

// View renders the main conversation view with header bar, external conflict
// banner, virtualized timeline list, image preview dialog, and bottom composer slot.
func View(chat *state.ChatState, composerSlot func()) {
	ViewWithOptions(chat, composerSlot, Options{})
}

// ViewWithOptions renders the main conversation view with optional export save
// dialog, inspector toggle, new-session hero, and markdown rendering hooks.
func ViewWithOptions(chat *state.ChatState, composerSlot func(), opts Options) {
	viewWithOptions(chat, composerSlot, opts, nil)
}

func viewWithOptions(chat *state.ChatState, composerSlot func(), opts Options, onRowMount func(*state.TimelineRow)) {
	c := ui.Current()
	chat.Bind(c)
	if !opts.KeepAliveOnUnmount {
		ui.OnCleanup(chat.Dispose)
	}

	mdOpts := opts.MarkdownOptions
	if mdOpts == nil {
		mdOpts = NewMarkdownOptions()
	}

	previewImg := ui.NewSignal[*state.DecodedImage](nil)
	treeOpen := opts.TreeOpenSignal
	if treeOpen == nil {
		treeOpen = ui.NewSignal(false)
	}
	exportOpen := opts.ExportOpenSignal
	if exportOpen == nil {
		exportOpen = ui.NewSignal(false)
	}

	var picking atomic.Bool
	var unmounted atomic.Bool
	ui.OnCleanup(func() {
		unmounted.Store(true)
	})
	pickDraftDir := func() {
		if opts.PickDirectory == nil || opts.ComposerState == nil || !picking.CompareAndSwap(false, true) {
			return
		}
		cs := opts.ComposerState
		draftEpoch := cs.CaptureDraftEpoch()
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
					if cs.IsDraftEpoch(draftEpoch) {
						cs.ErrorMsg.Set("选择目录失败：" + err.Error())
					}
					return
				}
				if dir != "" {
					cs.SetDraftCwdIfEpoch(draftEpoch, dir)
				}
			})
		}()
	}

	ui.DialogFor(previewImg, func(img *state.DecodedImage, panel ui.Element) {
		panel.Style(s.Gap(12), s.Align(s.Center))
		ui.Image(func() ui.ImageSource { return img.Source }).
			Style(s.MaxWidth(760), s.MaxHeight(520), s.Radius(6))
		components.ActionButton("关闭", components.VariantSecondary, func() {
			previewImg.Set(nil)
		})
	})
	components.BranchTreeDialog(treeOpen, chat)
	components.ExportDialog(exportOpen, chat, opts.SaveFile)

	msgActions := components.MessageActions{
		IsBusy: chat.IsSessionBusy,
		OnFork: func(row *state.TimelineRow) {
			chat.ForkFrom(row, "")
		},
		OnEditFrom: func(row *state.TimelineRow) {
			chat.StartEditFrom(row)
		},
		OnSwitchBranch: func(leafID string) {
			chat.SwitchBranch(leafID, chat.EditWithSummary.Peek())
		},
	}

	var list *ui.ListElement[*state.TimelineRow, string]
	scrollAnchors := make(map[string]string)

	scrollToApprovalTarget := func(req state.ApprovalScrollRequest) {
		if list == nil || !list.Valid() {
			return
		}
		targetSID := req.SessionID
		if targetSID == "" {
			targetSID = chat.SessionID.Peek()
		}
		if targetSID == "" || chat.SessionID.Peek() != targetSID {
			return
		}
		items := chat.Items.Peek()
		for i, r := range items {
			if r.Kind != timeline.ItemApproval {
				continue
			}
			ap := r.Approval.Peek()
			if ap.Status != timeline.ApprovalPending {
				continue
			}
			if req.ApprovalID != "" && ap.ApprovalID != req.ApprovalID {
				continue
			}
			idx := i
			rowID := r.ID
			wantApprovalID := ap.ApprovalID
			ui.AfterFrame(func() {
				if list == nil || !list.Valid() {
					return
				}
				if chat.SessionID.Peek() != targetSID {
					return
				}
				curItems := chat.Items.Peek()
				if idx < 0 || idx >= len(curItems) || curItems[idx].ID != rowID {
					return
				}
				curAP := curItems[idx].Approval.Peek()
				if curAP.Status != timeline.ApprovalPending {
					return
				}
				if wantApprovalID != "" && curAP.ApprovalID != wantApprovalID {
					return
				}
				list.ScrollTo(idx, s.Center)
			})
			return
		}
	}

	// Capture scroll anchor BEFORE Items is replaced by a new session/branch snapshot.
	chat.RegisterBeforeSnapshot(func(prevSID, prevLeaf string) {
		key := prevSID + ":" + prevLeaf
		if list == nil || !list.Valid() || list.AtEnd() {
			delete(scrollAnchors, key)
			return
		}
		if first, _ := list.Visible(); first >= 0 {
			if items := chat.Items.Peek(); first < len(items) {
				scrollAnchors[key] = items[first].ID
			}
		}
	})
	ui.OnCleanup(func() {
		chat.RegisterBeforeSnapshot(nil)
	})

	// Jump to specific pending approval when requested directly or after a deferred session open.
	var lastAnchorSkipSeq uint64
	ui.Watch(chat.ScrollToApproval.Get, func(req, _ state.ApprovalScrollRequest) {
		if req.Seq == 0 {
			return
		}
		scrollToApprovalTarget(req)
	})
	ui.Watch(func() string {
		return chat.SessionID.Get() + ":" + chat.CurrentLeafID.Get()
	}, func(nextKey, _ string) {
		curSID := chat.SessionID.Peek()
		if req, ok := chat.ConsumePendingApprovalTarget(curSID); ok {
			lastAnchorSkipSeq = req.Seq
			scrollToApprovalTarget(req)
			return
		}
		if req := chat.ScrollToApproval.Peek(); req.FromSnapshot && req.Seq != 0 && req.Seq != lastAnchorSkipSeq && req.SessionID == curSID {
			// Skip scroll-anchor restoration when a snapshot-committed approval jump is pending.
			lastAnchorSkipSeq = req.Seq
			return
		}
		if anchorID, ok := scrollAnchors[nextKey]; ok && anchorID != "" {
			items := chat.Items.Peek()
			for i, r := range items {
				if r.ID == anchorID {
					idx := i
					ui.AfterFrame(func() {
						if list != nil && list.Valid() && chat.SessionID.Peek() == curSID {
							list.ScrollTo(idx, s.Start)
						}
					})
					break
				}
			}
		}
	})

	toggleRow := func(row *state.TimelineRow) {
		if list != nil && list.Valid() {
			list.HoldPlace()
		}
		chat.ToggleExpanded(row)
	}

	bar := c.TitleBar()
	winSize := c.Size()

	ui.Column().Style(
		s.Grow(1),
		s.MinHeight(0),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(theme.Colors.SurfaceCanvas),
	).Children(func() {
		// Unified 46pt top bar
		ui.Row().DragWindow().Style(
			theme.ToolbarStyle,
			s.Dynamic(func() s.Attr {
				b := bar.Get()
				h := max(b.Height, theme.ToolbarHeight)
				leftPad := float32(20)
				if opts.SidebarHidden != nil && opts.SidebarHidden() && b.Left > 0 {
					leftPad = b.Left + 12
				}
				return s.Of(s.Height(h), s.Padding(0, 16, 0, leftPad))
			}),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
				if opts.OnToggleSidebar != nil && opts.SidebarHidden != nil {
					ui.Show(opts.SidebarHidden, func() {
						components.IconButton(theme.IconSidebarToggle, "显示侧栏", opts.OnToggleSidebar)
						if opts.OnOpenPending != nil && opts.PendingCount != nil {
							ui.Show(func() bool { return opts.PendingCount() > 0 }, func() {
								ui.ButtonBase().
									Label(func() string { return fmt.Sprintf("待处理 %d", opts.PendingCount()) }).
									Style(
										s.Padding(2, 8),
										s.Radius(theme.RadiusPill),
										s.Background(theme.Colors.StatusWarningBg),
										s.Gap(4),
										s.Align(s.Center),
										s.NoShrink(true),
										s.Cursor(s.CursorPointer),
										theme.FocusRingStyle,
									).
									OnClick(opts.OnOpenPending).
									Children(func() {
										ui.Icon(theme.IconHand).Style(s.Width(13), s.Height(13), s.TextColor(theme.Colors.StatusWarning))
										ui.Text(func() string { return fmt.Sprintf("%d", opts.PendingCount()) }).
											Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(theme.Colors.StatusWarning), theme.TabularNums)
									})
							})
						}
					})
				}

				ui.Text(func() string {
					if t := chat.Title.Get(); t != "" {
						return t
					}
					if chat.SessionID.Get() == "" {
						return "新建会话"
					}
					return "新会话"
				}).Style(theme.TypeLabel, s.SingleLine(true), s.MinWidth(0))
			})

			if opts.TerminalButton != nil {
				ui.Show(func() bool { return chat.SessionID.Get() != "" }, opts.TerminalButton)
			}
			if opts.OnFiles != nil {
				btn := ui.Button("工作区").OnClick(opts.OnFiles)
				if opts.RegisterFilesFocus != nil {
					opts.RegisterFilesFocus(func() { btn.Focus() })
				}
			}
			// Right-side controls (hidden on New Session screen)
			ui.Show(func() bool { return chat.SessionID.Get() != "" }, func() {
				ui.Row().Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
					ui.ButtonBase().
						Label(func() string {
							if n := chat.Tree.Get().LeafCount; n > 1 {
								return fmt.Sprintf("分支树 (%d)", n)
							}
							return "分支树"
						}).
						Style(theme.BtnGhost, s.Padding(0, 8), s.Gap(6)).
						OnClick(func() { treeOpen.Set(true) }).
						Children(func() {
							ui.Icon(theme.IconGitBranch).Style(s.Width(15), s.Height(15))
							ui.Text(func() string {
								if n := chat.Tree.Get().LeafCount; n > 0 {
									return fmt.Sprintf("分支 %d", n)
								}
								return "分支"
							}).Style(s.FontSize(13), s.FontWeight(s.Medium), theme.TabularNums, s.NoWrap(true))
						})

					components.IconButtonStateful(theme.IconExport, "导出", nil, func() bool {
						return len(chat.Items.Get()) == 0
					}, func() {
						exportOpen.Set(true)
					})

					if opts.OnToggleInspector != nil {
						components.IconButtonStateful(theme.IconInspectorToggle, "会话详情", opts.InspectorOpen, nil, opts.OnToggleInspector)
					}
				})
			})
		})

		// MessageArea — strictly bounded for virtualized ui.List (never inside ScrollView).
		ui.Column().Style(
			s.Grow(1),
			s.MinHeight(0),
			s.Width(s.Fill),
			s.Position(s.Relative),
		).Children(func() {
			list = ui.List(chat.Items, func(r *state.TimelineRow) string { return r.ID }, func(row *state.TimelineRow, _ ui.ListRow) {
				if onRowMount != nil {
					onRowMount(row)
				}
				// Center each row to the shared 736pt reading column.
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingMaxWidth)).Children(func() {
						switch row.Kind {
						case timeline.ItemUser:
							components.UserBubble(row, func(img *state.DecodedImage) {
								previewImg.Set(img)
							}, msgActions)
						case timeline.ItemThinking:
							components.ThinkingBlock(row, toggleRow)
						case timeline.ItemAssistant:
							components.AssistantMarkdown(row, mdOpts, msgActions)
						case timeline.ItemToolCall:
							var review func(func())
							if opts.OnReview != nil {
								review = func(focus func()) {
									opts.OnReview(row, func() {
										if list == nil || !list.Valid() {
											return
										}
										for i, it := range chat.Items.Peek() {
											if it == row {
												list.ScrollTo(i, s.Center)
												ui.AfterFrame(focus)
												return
											}
										}
									})
								}
							}
							components.ToolCallCard(row, toggleRow, review)
						case timeline.ItemApproval:
							components.ApprovalCard(row, chat.ResolveApproval)
						case timeline.ItemNotice:
							components.NoticeBanner(row, chat.ReloadCurrent, toggleRow)
						}
					})
				})
			}).
				FollowEnd().
				EstimatedRowHeight(96).
				RowStyle(s.Padding(6, 24)).
				Label("Conversation timeline").
				Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill))

			// Empty / New Session Hero state inside the list
			list.Children(func() {
				renderEmptyOrHero(chat, opts, winSize, pickDraftDir)
			})

			// Floating jump-to-bottom button when scrolled away from end.
			ui.Show(func() bool {
				return len(chat.Items.Get()) > 0 && list != nil && !list.AtEnd()
			}, func() {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Bottom(16),
					s.Right(24),
					s.ZIndex(10),
				).Children(func() {
					ui.ButtonBase().
						Label(func() string {
							st := chat.Status.Get().State
							if st == runner.StateRunning || st == runner.StateAwaitingApproval {
								return "↓ 有新内容"
							}
							return "↓ 回到底部"
						}).
						Style(theme.BtnSecondary, theme.OverlayPanelStyle, s.Radius(theme.RadiusPill), s.Padding(0, 14)).
						OnClick(func() {
							if list != nil && list.Valid() {
								list.ScrollToEnd()
							}
						}).
						Children(func() {
							ui.Text(func() string {
								st := chat.Status.Get().State
								if st == runner.StateRunning || st == runner.StateAwaitingApproval {
									return "↓ 有新内容"
								}
								return "↓ 回到底部"
							}).Style(s.FontSize(13), s.FontWeight(s.Medium), s.NoWrap(true))
						})
				})
			})
		})

		// Sticky ConflictBanner directly above composer (preserves user draft).
		ui.Show(func() bool { return chat.ConflictMsg.Get() != "" }, func() {
			ui.Column().Style(s.NoShrink(true), s.Width(s.Fill), s.Align(s.Center), s.Padding(6, 24, 0, 24)).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingMaxWidth)).Children(func() {
					components.ConflictBanner(chat.ConflictMsg, chat.ReloadCurrent)
				})
			})
		})

		// ComposerSlot (centered to the exact same 736pt reading column inside composer)
		if composerSlot != nil {
			composerSlot()
		}
	})
}

func renderEmptyOrHero(chat *state.ChatState, opts Options, winSize ui.Reader[ui.Size], pickDraftDir func()) {
	ui.Show(func() bool { return chat.SessionID.Get() == "" }, func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(24),
			s.Gap(16),
		).Children(func() {
			// Hero spacer + centered brand mark
			ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(14)).Children(func() {
				ui.Icon(theme.IconBird).Style(s.Width(42), s.Height(42), s.TextColor(theme.Colors.ActionPrimary))
				ui.Text("今天想做什么？").Style(theme.TypeDisplay)

				if opts.ComposerState != nil {
					cs := opts.ComposerState
					ui.ButtonBase().
						Label("选择项目目录").
						Style(theme.BtnGhost, s.Padding(6, 12), s.Gap(8)).
						OnClick(pickDraftDir).
						Children(func() {
							ui.Icon(theme.IconFolder).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.TextSecondary))
							ui.Text(func() string {
								cwd := cs.DraftCwd.Get()
								if cwd == "" {
									return "选择项目目录…"
								}
								return filepath.Base(cwd)
							}).Style(theme.TypeLabel)
							ui.Icon(theme.IconChevronDown).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.TextMuted))
						})

					ui.Show(func() bool { return len(cs.AvailableModels.Get()) == 0 }, func() {
						ui.Row().Style(theme.BannerWarning, s.MaxWidth(420), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("尚未配置可用模型").Style(s.FontSize(13), s.TextColor(theme.Colors.StatusWarning))
							if opts.OnOpenSettings != nil {
								components.ActionButton("配置模型…", components.VariantSecondary, opts.OnOpenSettings)
							}
						})
					})
				}
			})

			// Starter suggestion cards (hidden once user starts typing or window is short)
			if opts.ComposerState != nil {
				cs := opts.ComposerState
				ui.Show(func() bool {
					return strings.TrimSpace(cs.Draft.Get()) == "" && (winSize.Get().Height == 0 || winSize.Get().Height >= 600)
				}, func() {
					ui.Row().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingMaxWidth), s.Gap(16)).Children(func() {
						starterCard(theme.IconLayers, "梳理项目结构", "请梳理当前项目的目录结构、核心模块与主要数据流。", cs)
						starterCard(theme.IconGitBranch, "检查最近改动", "请查看最近的 Git 改动，总结变更点并指出潜在风险。", cs)
						starterCard(theme.IconCheckCircle, "补充单元测试", "请检查关键业务逻辑的测试覆盖情况，为缺少测试的路径补充单元测试。", cs)
					})
				})
			}
		})
	}, func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(6),
			s.Padding(24),
		).Children(func() {
			ui.Text("开始对话").Style(theme.TypeTitle)
			ui.Text("在下方输入任务指令，支持多行输入、截图粘贴与文件拖拽。").Style(theme.TypeMeta)
		})
	})
}

func starterCard(icon *ui.SVG, title, prompt string, cs *state.ComposerState) {
	ui.ButtonBase().
		Label(title).
		Style(
			s.Grow(1),
			s.Basis(0),
			s.MinHeight(86),
			s.Padding(16),
			s.Radius(theme.RadiusResult),
			s.BorderWidth(1),
			s.BorderColor(theme.Colors.BorderSubtle),
			s.Background(theme.Colors.SurfaceCanvas),
			s.Hover(s.Background(theme.Colors.SurfaceHover), s.BorderColor(theme.Colors.BorderControl)),
			s.Pressed(s.Background(theme.Colors.SurfacePressed)),
			s.Direction(s.Vertical),
			s.Justify(s.SpaceBetween),
			s.Align(s.Start),
			s.Gap(10),
			theme.FocusRingStyle,
			theme.HoverTransition,
		).
		OnClick(func() {
			cs.Draft.Set(prompt)
			cs.FocusInput()
		}).
		Children(func() {
			ui.Icon(icon).Style(s.Width(18), s.Height(18), s.TextColor(theme.Colors.ActionPrimary))
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
				ui.Text(title).Style(theme.TypeLabel, s.SingleLine(true), s.MinWidth(0))
				ui.Icon(theme.IconArrowUpRight).Style(s.Width(14), s.Height(14), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
			})
		})
}
