package components

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// BranchTreeDialog displays the full navigable session tree using a left-tree
// / right-preview layout (collapsing vertically on narrow windows < 680pt).
// Clicking a node previews it without altering the active leaf; switching
// requires explicitly clicking "切换到此处".
func BranchTreeDialog(open *ui.Signal[bool], chat *state.ChatState) {
	c := ui.Current()
	winSize := c.Size()
	selectedID := ui.NewSignal("")

	ui.Watch(open.Get, func(on, prev bool) {
		if on && !prev {
			selectedID.Set(chat.CurrentLeafID.Peek())
		}
	})

	findNode := func(id string) (timeline.TreeNode, bool) {
		for _, n := range chat.Tree.Peek().Nodes {
			if n.EntryID == id {
				return n, true
			}
		}
		return timeline.TreeNode{}, false
	}

	buildAncestors := func(id string) []timeline.TreeNode {
		nodes := chat.Tree.Peek().Nodes
		byID := make(map[string]timeline.TreeNode, len(nodes))
		for _, n := range nodes {
			byID[n.EntryID] = n
		}
		var chain []timeline.TreeNode
		cur, ok := byID[id]
		seen := make(map[string]bool)
		for ok && cur.ParentID != "" && !seen[cur.ParentID] {
			seen[cur.ParentID] = true
			p, exists := byID[cur.ParentID]
			if !exists {
				break
			}
			chain = append(chain, p)
			cur = p
		}
		slices.Reverse(chain)
		return chain
	}

	ui.Dialog(open, func(panel ui.Element) {
		panel.Style(s.Width(780), s.MaxWidth(s.Percent(92)), s.MaxHeight(600), s.Padding(18), s.Gap(12))

		// Header
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Icon(theme.IconGitBranch).Style(s.Width(18), s.Height(18), s.TextColor(theme.Colors.TextSecondary))
				ui.Text("会话分支树").Style(theme.TypeTitle)
				ui.Show(func() bool { return chat.Tree.Get().LeafCount > 1 }, func() {
					ui.Row().Style(
						s.Padding(2, 7),
						s.Radius(theme.RadiusPill),
						s.Background(theme.Colors.SurfaceSelected),
						s.Align(s.Center),
					).Children(func() {
						ui.Text(func() string {
							return fmt.Sprintf("%d 条分支", chat.Tree.Get().LeafCount)
						}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.TextSecondary), theme.TabularNums)
					})
				})
			})
			IconButton(theme.IconClose, "关闭", func() {
				open.Set(false)
			})
		})

		SectionDivider()

		isStacked := func() bool {
			w := winSize.Get().Width
			return w > 0 && w < 680
		}

		renderTreePane := func() {
			ui.ScrollView().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.MinHeight(180),
				s.MaxHeight(420),
				s.Width(s.Fill),
			).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(4), s.Padding(0, 4, 0, 0)).Children(func() {
					ui.Show(func() bool {
						return chat.CurrentLeafID.Get() == "" || len(chat.Tree.Get().Nodes) == 0
					}, func() {
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(8, 10),
							s.Radius(theme.RadiusList),
							s.Background(theme.Colors.SurfaceGroup),
							s.BorderWidth(1),
							s.BorderColor(theme.Colors.BorderSubtle),
							s.Align(s.Center),
							s.Gap(8),
						).Children(func() {
							StatusBadge("空根节点", BadgeNeutral)
							ui.Text("尚无已落盘分支节点").Style(theme.TypeCaption)
						})
					})

					ui.DynamicOn(func() string {
						var b strings.Builder
						b.WriteString(chat.CurrentLeafID.Get())
						b.WriteByte('|')
						for _, n := range chat.Tree.Get().Nodes {
							b.WriteString(n.EntryID)
							if n.OnActivePath {
								b.WriteByte('*')
							}
							b.WriteByte(',')
						}
						return b.String()
					}, func(_ string) {
						nodes := chat.Tree.Peek().Nodes
						curLeaf := chat.CurrentLeafID.Peek()
						for _, node := range nodes {
							n := node
							indent := float32(min(n.Depth, 8) * 14)
							isCurrentLeaf := curLeaf == n.EntryID
							preview := strings.TrimSpace(n.Preview)
							if preview == "" {
								preview = "(无文本预览)"
							}

							ui.Row().Style(s.Width(s.Fill), s.Padding(0, 0, 0, indent)).Children(func() {
								ui.ButtonBase().
									Label(treeNodeLabel(n)+" "+preview).
									Style(
										s.Width(s.Fill),
										s.Padding(7, 10),
										s.Gap(8),
										s.Align(s.Center),
										s.Justify(s.Start),
										s.Radius(theme.RadiusList),
										s.Cursor(s.CursorPointer),
										theme.FocusRingStyle,
										s.Dynamic(func() s.Attr {
											bg := theme.Colors.SurfaceCanvas
											if selectedID.Get() == n.EntryID {
												bg = theme.Colors.SurfaceSelected
											} else if n.OnActivePath {
												bg = theme.Colors.SurfaceGroup
											}
											if n.OnActivePath {
												return s.Of(
													s.Background(bg),
													s.BorderWidth(1, 1, 1, 3),
													s.BorderColor(theme.Colors.ActionPrimary),
												)
											}
											return s.Of(
												s.Background(bg),
												s.BorderWidth(1),
												s.BorderColor(theme.Colors.BorderSubtle),
											)
										}),
									).
									OnClick(func() {
										selectedID.Set(n.EntryID)
									}).
									Children(func() {
										ui.Row().Style(s.Padding(1, 5), s.Radius(4), s.Background(theme.Colors.SurfaceSelected), s.NoShrink(true)).Children(func() {
											ui.Text(treeNodeLabel(n)).Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(theme.Colors.TextSecondary))
										})
										if n.Depth > 8 {
											ui.Text(fmt.Sprintf("L%d", n.Depth+1)).Style(theme.TypeCaption, s.NoShrink(true))
										}
										ui.Text(preview).Style(s.FontSize(13), s.TextColor(theme.Colors.TextPrimary), s.SingleLine(true), s.Grow(1), s.MinWidth(0))
										if isCurrentLeaf {
											StatusBadge("当前", BadgeSuccess)
										}
									})
							})
						}
					})
				})
			})
		}

		renderPreviewPane := func() {
			ui.Column().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Padding(14),
				s.Gap(12),
				s.Radius(theme.RadiusResult),
				s.Background(theme.Colors.SurfaceGroup),
				s.BorderWidth(1),
				s.BorderColor(theme.Colors.BorderSubtle),
			).Children(func() {
				ui.DynamicOn(func() string {
					return selectedID.Get() + "|" + chat.CurrentLeafID.Get()
				}, func(_ string) {
					id := selectedID.Peek()
					if id == "" {
						ui.Text("在左侧选择一个节点以预览详情").Style(theme.TypeMeta)
						return
					}
					node, ok := findNode(id)
					if !ok {
						ui.Text("所选节点已不在当前会话树中").Style(theme.TypeMeta)
						return
					}

					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							StatusBadge(treeNodeLabel(node), BadgeNeutral)
							if id == chat.CurrentLeafID.Peek() {
								StatusBadge("当前", BadgeSuccess)
							}
						})
						if !node.Timestamp.IsZero() {
							ui.Text(node.Timestamp.Local().Format("01-02 15:04:05")).Style(theme.TypeCaption, theme.TabularNums)
						}
					})

					// Ancestor path breadcrumbs
					ancestors := buildAncestors(id)
					if len(ancestors) > 0 {
						ui.Row().Style(s.Width(s.Fill), s.Gap(4), s.Wrap(true), s.Align(s.Center)).Children(func() {
							ui.Text("祖先：").Style(theme.TypeCaption)
							for i, a := range ancestors {
								anc := a
								if i > 0 {
									ui.Text("›").Style(theme.TypeCaption)
								}
								ui.ButtonBase().
									Label("跳转祖先 "+treeNodeLabel(anc)).
									Style(s.Padding(1, 5), s.Radius(4), s.Background(theme.Colors.SurfaceCanvas), s.Hover(s.Background(theme.Colors.SurfaceHover)), s.Cursor(s.CursorPointer), theme.FocusRingStyle).
									OnClick(func() {
										selectedID.Set(anc.EntryID)
									}).
									Children(func() {
										ui.Text(treeNodeLabel(anc)).Style(s.FontSize(11), s.TextColor(theme.Colors.TextSecondary))
									})
							}
						})
					}

					ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(100), s.MaxHeight(220)).Children(func() {
						preview := strings.TrimSpace(node.Preview)
						if preview == "" {
							preview = "(无文本预览)"
						}
						ui.Text(preview).Selectable().Style(theme.Body)
					})
				})

				SectionDivider()

				ui.Checkbox(chat.EditWithSummary, "切换分支时生成放弃分支摘要（会调用当前模型，可能产生费用）")

				ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
					ActionButton("关闭", VariantSecondary, func() {
						open.Set(false)
					})
					ui.ButtonBase().
						Label("切换到此处").
						Style(theme.BtnPrimary).
						Disabled(func() bool {
							id := selectedID.Get()
							return chat.IsSessionBusy() || id == "" || id == chat.CurrentLeafID.Get()
						}).
						OnClick(func() {
							id := selectedID.Peek()
							if id == "" || id == chat.CurrentLeafID.Peek() {
								return
							}
							chat.SwitchBranch(id, chat.EditWithSummary.Peek())
							open.Set(false)
						}).
						Children(func() {
							ui.Text("切换到此处").Style(s.NoWrap(true))
						})
				})
			})
		}

		// Adaptive split: horizontal side-by-side (>=680pt) vs vertical stacked (<680pt).
		ui.Show(isStacked, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Grow(1), s.MinHeight(0)).Children(func() {
				renderTreePane()
				renderPreviewPane()
			})
		}, func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Grow(1), s.MinHeight(0)).Children(func() {
				ui.Box().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(renderTreePane)
				ui.Box().Style(s.Width(300), s.NoShrink(true)).Children(renderPreviewPane)
			})
		})
	})
}

func treeNodeLabel(n timeline.TreeNode) string {
	switch n.EntryType {
	case "message":
		if n.Role == "user" {
			return "User"
		}
		if n.Role == "assistant" {
			return "Assistant"
		}
		return "Message"
	case "compaction":
		return "Compaction"
	case "branch_summary":
		return "Summary"
	default:
		return n.EntryType
	}
}
