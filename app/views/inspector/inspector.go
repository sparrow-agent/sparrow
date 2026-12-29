// Package inspector renders the right-hand contextual session inspector panel
// displaying working directory, local branch tree with preview-before-switch,
// model & permissions summary, token/cost usage, and manual compaction.
package inspector

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// Options configures callbacks for the inspector panel.
type Options struct {
	OnClose      func()
	OnOpenTree   func()
	OnCompact    func()
	OnManageDirs func()
}

// View renders the 296pt right-side session inspector panel.
func View(chat *state.ChatState, composer *state.ComposerState, opts Options) {
	if chat == nil {
		return
	}

	previewNodeID := ui.NewSignal("")
	ui.Watch(func() string {
		return chat.SessionID.Get() + ":" + chat.CurrentLeafID.Get()
	}, func(_, _ string) {
		previewNodeID.Set("")
	})

	compactDisabled := func() bool {
		if chat.SessionID.Get() == "" {
			return true
		}
		if chat.Status.Get().State != runner.StateIdle {
			return true
		}
		if chat.BranchSwitching.Get() {
			return true
		}
		if composer != nil && (composer.ConfigPending.Get() || composer.Submitting.Get()) {
			return true
		}
		return false
	}

	findNode := func(id string) (timeline.TreeNode, bool) {
		for _, n := range chat.Tree.Peek().Nodes {
			if n.EntryID == id {
				return n, true
			}
		}
		return timeline.TreeNode{}, false
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(theme.Colors.SurfaceCanvas),
		s.BorderWidth(0, 0, 0, 1),
		s.BorderColor(theme.Colors.BorderSubtle),
	).Children(func() {
		// Header
		ui.Row().DragWindow().Style(
			s.NoShrink(true),
			s.Width(s.Fill),
			s.Height(theme.ToolbarHeight),
			s.Padding(0, 12, 0, 20),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(theme.Colors.BorderSubtle),
		).Children(func() {
			ui.Text("会话详情").Style(theme.TypeTitle)
			components.IconButton(theme.IconClose, "关闭详情", func() {
				if opts.OnClose != nil {
					opts.OnClose()
				}
			})
		})

		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(16, 20), s.Gap(20)).Children(func() {
				// 1. 工作目录
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					ui.Text("工作目录").Style(theme.TypeMeta)
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Icon(theme.IconFolder).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.TextSecondary), s.NoShrink(true))
							ui.Text(func() string {
								cwd := chat.Cwd.Get()
								if cwd == "" {
									return "未选择"
								}
								return filepath.Base(cwd)
							}).Style(theme.TypeLabel, s.SingleLine(true), s.MinWidth(0))
						})
						ui.Show(func() bool { return chat.Cwd.Get() != "" }, func() {
							components.CopyButton("复制目录路径", func() string { return chat.Cwd.Peek() })
						})
					})
					ui.Show(func() bool { return chat.Cwd.Get() != "" }, func() {
						ui.Text(func() string {
							return state.ShortenPath(chat.Cwd.Get())
						}).Selectable().Style(theme.TypeCaption, s.BreakAll(true))
					})
				})

				components.SectionDivider()

				// 2. 会话分支 (click node to preview, then confirm switch)
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("会话分支").Style(theme.TypeMeta)
						components.IconButton(theme.IconExpand, "展开完整分支树", func() {
							if opts.OnOpenTree != nil {
								opts.OnOpenTree()
							}
						})
					})

					ui.DynamicOn(func() branchLocalKey {
						tree := chat.Tree.Get()
						leafID := chat.CurrentLeafID.Get()
						return branchLocalKey{leafID: leafID, nodeCount: len(tree.Nodes), leafCount: tree.LeafCount}
					}, func(_ branchLocalKey) {
						v := buildLocalBranchView(chat.Tree.Peek(), chat.CurrentLeafID.Peek())
						if len(v.nodes) == 0 {
							ui.Text("暂无分支记录").Style(theme.TypeCaption)
							return
						}
						ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
							for i, n := range v.nodes {
								nodeID := n.EntryID
								isCurrent := nodeID == v.leafID
								indent := float32(min(i, 4) * 12)
								label := strings.TrimSpace(n.Preview)
								if label == "" {
									label = treeNodeFallbackLabel(n)
								}
								ui.ButtonBase().
									Label(label).
									Style(
										s.Width(s.Fill),
										s.Padding(6, 10, 6, 10+indent),
										s.Radius(theme.RadiusList),
										s.Align(s.Center),
										s.Justify(s.Start),
										s.Gap(8),
										s.Cursor(s.CursorPointer),
										theme.FocusRingStyle,
										s.Dynamic(func() s.Attr {
											if previewNodeID.Get() == nodeID && !isCurrent {
												return s.Background(theme.Colors.SurfaceSelected)
											}
											if isCurrent {
												return s.Background(theme.Colors.MessageUser)
											}
											return s.Hover(s.Background(theme.Colors.SurfaceHover))
										}),
									).
									OnClick(func() {
										if isCurrent {
											previewNodeID.Set("")
											return
										}
										previewNodeID.Set(nodeID)
									}).
									Children(func() {
										dotColor := theme.Colors.TextMuted
										if isCurrent {
											dotColor = theme.Colors.ActionPrimary
										}
										ui.Box().Style(s.Width(6), s.Height(6), s.Radius(theme.RadiusPill), s.Background(dotColor), s.NoShrink(true))
										ui.Text(label).Style(
											s.FontSize(13),
											s.SingleLine(true),
											s.Grow(1),
											s.MinWidth(0),
											s.Dynamic(func() s.Attr {
												if isCurrent {
													return s.Of(s.FontWeight(s.Medium), s.TextColor(theme.Colors.MessageOnUser))
												}
												return s.TextColor(theme.Colors.TextSecondary)
											}),
										)
										if isCurrent {
											ui.Text("当前").Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusSuccess), s.NoShrink(true))
										}
									})
							}
						})
					})

					// Inline preview confirmation card when a non-current node is selected
					ui.Show(func() bool {
						id := previewNodeID.Get()
						return id != "" && id != chat.CurrentLeafID.Get()
					}, func() {
						ui.Column().Style(
							s.Width(s.Fill),
							s.Padding(10, 12),
							s.Gap(8),
							s.Radius(theme.RadiusList),
							s.Background(theme.Colors.SurfaceGroup),
							s.BorderWidth(1),
							s.BorderColor(theme.Colors.BorderSubtle),
						).Children(func() {
							ui.Text(func() string {
								if n, ok := findNode(previewNodeID.Get()); ok {
									return "预览 · " + treeNodeFallbackLabel(n)
								}
								return "预览节点"
							}).Style(theme.TypeCaption, s.FontWeight(s.Medium))
							ui.Text(func() string {
								if n, ok := findNode(previewNodeID.Get()); ok {
									if p := strings.TrimSpace(n.Preview); p != "" {
										return p
									}
								}
								return "(无文本预览)"
							}).Selectable().Style(s.FontSize(12.5), s.TextColor(theme.Colors.TextPrimary))
							ui.Checkbox(chat.EditWithSummary, "生成放弃分支摘要（调用当前模型，可能产生费用）")
							ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(6), s.Wrap(true)).Children(func() {
								components.ActionButton("取消预览", components.VariantGhost, func() {
									previewNodeID.Set("")
								})
								ui.ButtonBase().
									Label("切换到此节点").
									Style(theme.BtnPrimary, s.MinHeight(28), s.Padding(0, 10)).
									Disabled(chat.IsSessionBusy).
									OnClick(func() {
										target := previewNodeID.Peek()
										if target == "" {
											return
										}
										previewNodeID.Set("")
										chat.SwitchBranch(target, chat.EditWithSummary.Peek())
									}).
									Children(func() {
										ui.Text("切换到此节点").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.NoWrap(true))
									})
							})
						})
					})
				})

				components.SectionDivider()

				// 3. 模型与权限
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Text("模型与权限").Style(theme.TypeMeta)
					kvRow("模型", func() string {
						if m := chat.Model.Get(); m != "" {
							return state.ShortModelName(m)
						}
						return "未选择"
					})
					kvRow("服务商", func() string {
						if p := chat.Provider.Get(); p != "" {
							return p
						}
						return "未知"
					})
					kvRow("思考强度", func() string {
						if th := chat.Thinking.Get(); th != "" {
							return th
						}
						return "off"
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
						ui.Text("工具权限").Style(theme.TypeMeta)
						if opts.OnManageDirs != nil {
							ui.ButtonBase().
								Label("查看工具审批说明").
								Style(s.TextColor(theme.Colors.StatusInfo), s.FontSize(13), s.Cursor(s.CursorPointer), theme.FocusRingStyle).
								OnClick(opts.OnManageDirs).
								Children(func() {
									ui.Text("查看说明").Style(s.FontSize(13), s.TextColor(theme.Colors.StatusInfo))
								})
						} else {
							ui.Text("查看说明").Style(s.FontSize(13), s.TextColor(theme.Colors.TextPrimary))
						}
					})
				})

				components.SectionDivider()

				// 4. 用量
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Text("用量").Style(theme.TypeMeta)

					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("上下文").Style(theme.TypeMeta)
							ui.Text(func() string {
								u := chat.Usage.Get()
								if u.ContextWindowTokens > 0 {
									ratio := contextRatio(u)
									return fmt.Sprintf("%d%%", int(math.Round(ratio*100)))
								}
								if u.ContextUsedTokens > 0 {
									return state.FormatTokenCount(u.ContextUsedTokens)
								}
								return "暂无统计"
							}).Style(s.FontSize(13), s.FontWeight(s.Medium), theme.TabularNums, s.Dynamic(func() s.Attr {
								ratio := contextRatio(chat.Usage.Get())
								switch {
								case ratio >= 0.95:
									return s.TextColor(theme.Colors.StatusDanger)
								case ratio >= 0.80:
									return s.TextColor(theme.Colors.StatusWarning)
								default:
									return s.TextColor(theme.Colors.TextPrimary)
								}
							}))
						})

						// Context progress bar
						ui.Box().Style(
							s.Width(s.Fill),
							s.Height(6),
							s.Radius(theme.RadiusPill),
							s.Background(theme.Colors.SurfaceSelected),
							s.Overflow(s.Clip),
						).Children(func() {
							ui.Box().Style(
								s.Height(6),
								s.Radius(theme.RadiusPill),
								s.Dynamic(func() s.Attr {
									ratio := contextRatio(chat.Usage.Get())
									col := theme.Colors.ActionPrimary
									if ratio >= 0.95 {
										col = theme.Colors.StatusDanger
									} else if ratio >= 0.80 {
										col = theme.Colors.StatusWarning
									}
									return s.Of(s.Width(s.Percent(float32(ratio*100))), s.Background(col))
								}),
							)
						})

						ui.Show(func() bool {
							return contextRatio(chat.Usage.Get()) >= 0.80
						}, func() {
							ui.Text(func() string {
								if contextRatio(chat.Usage.Get()) >= 0.95 {
									return "上下文接近上限，建议立即压缩"
								}
								return "上下文占用较高，可考虑压缩"
							}).Style(s.FontSize(12), s.Dynamic(func() s.Attr {
								if contextRatio(chat.Usage.Get()) >= 0.95 {
									return s.TextColor(theme.Colors.StatusDanger)
								}
								return s.TextColor(theme.Colors.StatusWarning)
							}))
						})
					})

					kvRow("缓存命中率", func() string {
						u := chat.Usage.Get()
						if !u.HasCacheActivity {
							return "暂无统计"
						}
						ratio := u.CacheHitRatio
						if ratio < 0 {
							ratio = 0
						}
						if ratio > 1 {
							ratio = 1
						}
						return fmt.Sprintf("%d%%", int(math.Round(ratio*100)))
					})
					kvRow("预估费用", func() string {
						cost := chat.Usage.Get().TotalCostUSD
						if cost <= 0 {
							return "暂无统计"
						}
						return state.FormatCostUSD(cost)
					})

					ui.ButtonBase().
						Label("压缩上下文").
						Disabled(compactDisabled).
						Style(theme.BtnSecondary, s.Width(s.Fill), s.Margin(4, 0, 0, 0)).
						OnClick(func() {
							if opts.OnCompact != nil {
								opts.OnCompact()
							}
						}).
						Children(func() {
							ui.Icon(theme.IconMinimize).Style(s.Width(14), s.Height(14))
							ui.Text("压缩上下文").Style(s.NoWrap(true))
						})
				})
			})
		})
	})
}

func kvRow(label string, valFn func() string) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Wrap(true)).Children(func() {
		ui.Text(label).Style(theme.TypeMeta)
		ui.Text(valFn).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(theme.Colors.TextPrimary), theme.TabularNums)
	})
}

func contextRatio(u timeline.UsageSnapshot) float64 {
	if u.ContextWindowTokens <= 0 {
		return 0
	}
	r := u.ContextUsageRatio
	if r == 0 && u.ContextUsedTokens > 0 {
		r = float64(u.ContextUsedTokens) / float64(u.ContextWindowTokens)
	}
	if r < 0 {
		return 0
	}
	if r > 1 {
		return 1
	}
	return r
}

type branchLocalKey struct {
	leafID    string
	nodeCount int
	leafCount int
}

type branchLocalView struct {
	leafID string
	nodes  []timeline.TreeNode
}

func buildLocalBranchView(tree timeline.TreeSnapshot, leafID string) branchLocalView {
	if len(tree.Nodes) == 0 {
		return branchLocalView{leafID: leafID}
	}
	var active []timeline.TreeNode
	for _, n := range tree.Nodes {
		if n.OnActivePath || n.EntryID == leafID {
			active = append(active, n)
		}
	}
	if len(active) == 0 {
		active = tree.Nodes
	}
	if len(active) > 5 {
		active = active[len(active)-5:]
	}
	return branchLocalView{leafID: leafID, nodes: active}
}

func treeNodeFallbackLabel(n timeline.TreeNode) string {
	switch n.EntryType {
	case "message":
		if n.Role == "user" {
			return "用户消息"
		}
		if n.Role == "assistant" {
			return "助手回复"
		}
		return "消息节点"
	case "compaction":
		return "上下文压缩"
	case "branch_summary":
		return "分支摘要"
	default:
		if n.EntryType != "" {
			return n.EntryType
		}
		return "空根节点"
	}
}
