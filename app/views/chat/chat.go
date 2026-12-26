// Package chat implements the virtualized main conversation view.
package chat

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// Options configures optional host integrations for the chat view.
type Options struct {
	SaveFile           func(mygo.SaveDialogOptions) (string, error)
	MarkdownOptions    *markdown.Options
	KeepAliveOnUnmount bool
}

// NewMarkdownOptions returns the shared markdown.Options used for assistant
// streaming replies, restricting external links to http, https, and mailto.
func NewMarkdownOptions() *markdown.Options {
	return &markdown.Options{
		PreserveLineBreaks: true,
		OnLink: func(rawURL string) bool {
			if strings.HasPrefix(rawURL, "http://") ||
				strings.HasPrefix(rawURL, "https://") ||
				strings.HasPrefix(rawURL, "mailto:") {
				return false
			}
			return true
		},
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
// dialog and markdown rendering hooks.
func ViewWithOptions(chat *state.ChatState, composerSlot func(), opts Options) {
	viewWithOptions(chat, composerSlot, opts.MarkdownOptions, opts.SaveFile, opts.KeepAliveOnUnmount, nil)
}

func viewWithOptions(chat *state.ChatState, composerSlot func(), mdOpts *markdown.Options, saveFile func(mygo.SaveDialogOptions) (string, error), keepAlive bool, onRowMount func(*state.TimelineRow)) {
	c := ui.Current()
	chat.Bind(c)
	if !keepAlive {
		ui.OnCleanup(chat.Dispose)
	}

	if mdOpts == nil {
		mdOpts = NewMarkdownOptions()
	}

	previewImg := ui.NewSignal[*state.DecodedImage](nil)
	treeOpen := ui.NewSignal(false)
	exportOpen := ui.NewSignal(false)

	ui.DialogFor(previewImg, func(img *state.DecodedImage, panel ui.Element) {
		panel.Style(s.Gap(12), s.Align(s.Center))
		ui.Image(func() ui.ImageSource { return img.Source }).
			Style(s.MaxWidth(760), s.MaxHeight(520), s.Radius(6))
		ui.Button("关闭").OnClick(func() {
			previewImg.Set(nil)
		})
	})
	components.BranchTreeDialog(treeOpen, chat)
	components.ExportDialog(exportOpen, chat, saveFile)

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

	toggleRow := func(row *state.TimelineRow) {
		if list != nil && list.Valid() {
			list.HoldPlace()
		}
		chat.ToggleExpanded(row)
	}

	ui.Column().Style(
		s.Grow(1),
		s.MinHeight(0),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).Children(func() {
		// HeaderBar
		ui.Row().Style(
			s.NoShrink(true),
			s.Width(s.Fill),
			s.Padding(10, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
			s.Background(s.Palette.Surface),
			s.Gap(12),
		).Children(func() {
			ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(func() string {
					if t := chat.Title.Get(); t != "" {
						return t
					}
					if chat.SessionID.Get() == "" {
						return "Sparrow"
					}
					return "新会话"
				}).Style(theme.Subtitle, s.NoWrap(true), s.MaxLines(1))
				ui.Show(func() bool { return chat.Cwd.Get() != "" }, func() {
					ui.Text(func() string {
						return state.ShortenPath(chat.Cwd.Get())
					}).Style(theme.Muted, s.NoWrap(true), s.MaxLines(1))
				})
			})

			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(func() {
				ui.Show(func() bool { return chat.Model.Get() != "" }, func() {
					ui.Badge(chat.Model)
				})
				ui.Show(func() bool {
					th := chat.Thinking.Get()
					return th != "" && th != "off"
				}, func() {
					ui.Badge(func() string { return "Thinking: " + chat.Thinking.Get() })
				})
				ui.Button(func() string {
					if n := chat.Tree.Get().LeafCount; n > 1 {
						return fmt.Sprintf("分支树 (%d)", n)
					}
					return "分支树"
				}).
					Disabled(func() bool { return chat.SessionID.Get() == "" }).
					OnClick(func() { treeOpen.Set(true) })
				ui.Button("导出").
					Disabled(func() bool { return chat.SessionID.Get() == "" || len(chat.Items.Get()) == 0 }).
					OnClick(func() { exportOpen.Set(true) })
			})
		})

		// ConflictBanner
		ui.Show(func() bool { return chat.ConflictMsg.Get() != "" }, func() {
			ui.Column().Style(s.NoShrink(true), s.Width(s.Fill), s.Padding(8, 16, 0, 16)).Children(func() {
				components.ConflictBanner(chat.ConflictMsg, chat.ReloadCurrent)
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
					components.ToolCallCard(row, toggleRow)
				case timeline.ItemApproval:
					components.ApprovalCard(row, chat.ResolveApproval)
				case timeline.ItemNotice:
					components.NoticeBanner(row, chat.ReloadCurrent, toggleRow)
				}
			}).
				FollowEnd().
				EstimatedRowHeight(96).
				RowStyle(s.Padding(6, 16)).
				Label("Conversation timeline").
				Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill))

			// Empty state rendered inside the list only when Items is empty.
			list.Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(6),
					s.Padding(24),
				).Children(func() {
					ui.Text(func() string {
						if chat.SessionID.Get() == "" {
							return "开始新对话"
						}
						return "开始对话"
					}).Style(theme.Subtitle)
					ui.Text(func() string {
						if chat.SessionID.Get() == "" {
							return "直接在下方选择模型并输入任务指令即可发起新对话，或从左侧栏打开已有会话。"
						}
						return "在下方输入任务指令，支持多行输入、截图粘贴与文件拖拽。"
					}).Style(theme.Muted)
				})
			})

			// Floating jump-to-bottom button when scrolled away from end.
			ui.Show(func() bool {
				return len(chat.Items.Get()) > 0 && list != nil && !list.AtEnd()
			}, func() {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Bottom(16),
					s.Right(20),
					s.ZIndex(10),
				).Children(func() {
					ui.Button("↓ 回到底部").OnClick(func() {
						if list != nil && list.Valid() {
							list.ScrollToEnd()
						}
					})
				})
			})
		})

		// ComposerSlot
		if composerSlot != nil {
			composerSlot()
		}
	})
}
