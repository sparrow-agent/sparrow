package components

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// BranchTreeDialog displays the full navigable session tree, highlighting the
// active path and allowing the user to switch to any persisted entry.
func BranchTreeDialog(open *ui.Signal[bool], chat *state.ChatState) {
	ui.Dialog(open, func(panel ui.Element) {
		panel.Style(s.Width(680), s.MaxWidth(760), s.Gap(12))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Text("会话分支树").Style(theme.Title)
				ui.Show(func() bool { return chat.Tree.Get().LeafCount > 1 }, func() {
					ui.Badge(func() string {
						return fmt.Sprintf("%d 条分支", chat.Tree.Get().LeafCount)
					})
				})
			})
			ui.Button("关闭").OnClick(func() {
				open.Set(false)
			})
		})

		ui.Checkbox(chat.EditWithSummary, "切换分支时生成放弃分支摘要（会调用当前模型）")

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(440)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Show(func() bool { return len(chat.Tree.Get().Nodes) == 0 }, func() {
					ui.Text("当前会话暂无可浏览的历史节点。").Style(theme.Muted)
				})
				ui.For(func() []timeline.TreeNode { return chat.Tree.Get().Nodes }, func(n timeline.TreeNode) string {
					return n.EntryID
				}, func(node timeline.TreeNode) {
					indent := float32(min(node.Depth, 8) * 16)
					isCurrentLeaf := func() bool {
						return chat.CurrentLeafID.Get() == node.EntryID
					}
					isOnActive := func() bool {
						for _, cur := range chat.Tree.Get().Nodes {
							if cur.EntryID == node.EntryID {
								return cur.OnActivePath
							}
						}
						return false
					}
					rowStyle := s.Of(
						s.Width(s.Fill),
						s.Padding(6, 10),
						s.Gap(8),
						s.Align(s.Center),
						s.Radius(6),
						s.Background(s.Palette.Surface),
						s.Dynamic(func() s.Attr {
							if isOnActive() {
								return s.Of(s.BorderWidth(1, 1, 1, 3), s.BorderColor(s.Palette.Accent))
							}
							return s.Of(s.BorderWidth(1), s.BorderColor(s.Palette.Border))
						}),
					)

					ui.Row().Style(s.Width(s.Fill), s.Padding(0, 0, 0, indent)).Children(func() {
						ui.Row().Style(rowStyle).Children(func() {
							ui.Badge(treeNodeLabel(node))
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								preview := node.Preview
								if preview == "" {
									preview = "(无文本预览)"
								}
								ui.Text(preview).Style(theme.Body, s.NoWrap(true), s.MaxLines(1))
								if !node.Timestamp.IsZero() {
									ui.Text(node.Timestamp.Local().Format("01-02 15:04:05")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								}
							})

							ui.Show(isCurrentLeaf, func() {
								ui.Badge("当前")
							})
							ui.Show(func() bool { return !isCurrentLeaf() }, func() {
								entryID := node.EntryID
								ui.Button("切换到此处").
									Disabled(chat.IsSessionBusy).
									OnClick(func() {
										chat.SwitchBranch(entryID, chat.EditWithSummary.Peek())
										open.Set(false)
									})
							})
						})
					})
				})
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
