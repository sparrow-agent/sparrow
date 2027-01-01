// Package sidebar renders the redesigned Sparrow left navigation rail,
// search modal, global pending approvals modal, delete confirmation, and
// missing-cwd recovery modal.
package sidebar

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// Options configures host integrations for the sidebar view.
type Options struct {
	OnSchedules func()
	// PickDirectory opens a native directory chooser off the UI thread and
	// returns "" when canceled. When nil, mygo.Dialog.Open is used.
	PickDirectory func(title string) (string, error)
	// OnOpenSettings opens the independent settings window.
	OnOpenSettings func()
	// OnToggleSidebar collapses or closes the sidebar rail / overlay.
	OnToggleSidebar func()
	// OnAfterNavigate runs after a session or draft is selected (e.g. closing narrow overlay).
	OnAfterNavigate func()
	// ExternalDialogs skips mounting Search/Pending/Delete/MissingCwd dialogs
	// inside sidebar.View when the host shell mounts them once at root via
	// RenderGlobalDialogs so they stay alive when the sidebar is collapsed.
	ExternalDialogs bool
	// Now overrides time.Now for deterministic relative-time rendering in tests.
	Now func() time.Time
}

type sessionStatusKey struct {
	state       runner.RunState
	hasConflict bool
	lastError   string
}

type searchResultEntry struct {
	session     session.Summary
	projectName string
	projectCwd  string
}

// View renders the left-hand project and session navigation rail.
func View(sidebar *state.SidebarState, getWin func() *mygo.Window, opts Options) {
	c := ui.Current()
	sidebar.Bind(c)

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	pickDir := opts.PickDirectory
	if pickDir == nil {
		pickDir = func(title string) (string, error) {
			var parent *mygo.Window
			if getWin != nil {
				parent = getWin()
			}
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:            parent,
				Title:             title,
				Directory:         true,
				CreateDirectories: true,
			})
			if err != nil || len(paths) == 0 {
				return "", err
			}
			return paths[0], nil
		}
	}

	var picking atomic.Bool
	var unmounted atomic.Bool
	ui.OnCleanup(func() {
		unmounted.Store(true)
	})
	pickAndRun := func(title string, onPicked func(dir string)) {
		if !picking.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer picking.Store(false)
			dir, err := pickDir(title)
			if unmounted.Load() {
				return
			}
			c.Post(func() {
				if unmounted.Load() {
					return
				}
				if err != nil {
					msg := "选择目录失败：" + err.Error()
					sidebar.ErrorMsg.Set(msg)
					c.Toast(msg)
					return
				}
				if dir == "" {
					return
				}
				onPicked(dir)
			})
		}()
	}

	if !opts.ExternalDialogs {
		RenderGlobalDialogs(sidebar, getWin, opts)
	}

	bar := c.TitleBar()
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(theme.Colors.SurfaceSidebar),
		s.BorderWidth(0, 1, 0, 0),
		s.BorderColor(theme.Colors.BorderSubtle),
	).Children(func() {
		// Unified macOS TitleBar safe drag band with sidebar toggle button.
		ui.Row().DragWindow().Style(
			s.NoShrink(true),
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.End),
			s.Dynamic(func() s.Attr {
				b := bar.Get()
				h := max(b.Height, 40)
				leftPad := max(b.Left+8, 12)
				return s.Of(s.Height(h), s.Padding(0, 10, 0, leftPad))
			}),
		).Children(func() {
			if opts.OnToggleSidebar != nil {
				components.IconButton(theme.IconSidebarToggle, "隐藏侧栏", opts.OnToggleSidebar)
			}
		})

		// Brand header + fixed navigation entries.
		ui.Column().Style(s.Width(s.Fill), s.Padding(0, 10, 10, 10), s.Gap(2), s.NoShrink(true)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Padding(2, 8, 10, 8), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Icon(theme.IconBird).Style(s.Width(20), s.Height(20), s.TextColor(theme.Colors.ActionPrimary))
				ui.Text("Sparrow").Style(theme.TypeTitle)
			})

			// 新建会话 (⌘N)
			newActive := func() bool {
				return sidebar.ActiveSessionID.Get() == ""
			}
			ui.ButtonBase().
				Label("新建会话").
				Style(s.Dynamic(func() s.Attr {
					if newActive() {
						return theme.NavRowSelected
					}
					return theme.NavRow
				})).
				OnClick(func() {
					sidebar.StartNewDraft()
					if opts.OnAfterNavigate != nil {
						opts.OnAfterNavigate()
					}
				}).
				Children(func() {
					ui.Icon(theme.IconCompose).Style(s.Width(16), s.Height(16), s.NoShrink(true))
					ui.Text("新建会话").Style(s.FontSize(14), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
					ui.Text("⌘N").Style(theme.TypeCaption, s.NoShrink(true))
				})

			// 搜索会话 (⌘K)
			ui.ButtonBase().
				Label("搜索会话").
				Style(theme.NavRow).
				OnClick(func() {
					sidebar.SearchOpen.Set(true)
				}).
				Children(func() {
					ui.Icon(theme.IconSearch).Style(s.Width(16), s.Height(16), s.NoShrink(true))
					ui.Text("搜索会话").Style(s.FontSize(14), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
					ui.Text("⌘K").Style(theme.TypeCaption, s.NoShrink(true))
				})

			// 待处理 (always visible regardless of collapsed projects)
			ui.ButtonBase().
				Label(func() string {
					if n := sidebar.PendingCount.Get(); n > 0 {
						return fmt.Sprintf("待处理 %d", n)
					}
					return "待处理"
				}).
				Style(theme.NavRow).
				OnClick(func() {
					sidebar.PendingOpen.Set(true)
				}).
				Children(func() {
					ui.Icon(theme.IconInbox).Style(s.Width(16), s.Height(16), s.NoShrink(true))
					ui.Text("待处理").Style(s.FontSize(14), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
					ui.Show(func() bool { return sidebar.PendingCount.Get() > 0 }, func() {
						ui.Row().Style(
							s.MinWidth(20),
							s.Height(20),
							s.Padding(0, 6),
							s.Radius(theme.RadiusPill),
							s.Background(theme.Colors.StatusWarningBg),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
						).Children(func() {
							ui.Text(func() string {
								return fmt.Sprintf("%d", sidebar.PendingCount.Get())
							}).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(theme.Colors.StatusWarning), theme.TabularNums)
						})
					})
				})
			if opts.OnSchedules != nil {
				ui.ButtonBase().Label("定时任务").Style(theme.NavRow).OnClick(opts.OnSchedules).Children(func() {
					ui.Text("定时任务").Style(s.FontSize(14), s.FontWeight(s.Medium), s.Padding(0, 0, 0, 24))
				})
			}
		})
		// Inline error notice
		ui.Show(func() bool { return sidebar.ErrorMsg.Get() != "" }, func() {
			ui.Row().Style(theme.BannerError, s.Margin(0, 10, 6, 10), s.Width(s.Auto), s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(func() {
				ui.Text(sidebar.ErrorMsg).Style(s.FontSize(12), s.TextColor(theme.Colors.StatusDanger), s.Grow(1), s.MinWidth(0))
				ui.ButtonBase().Label("关闭错误提示").Style(theme.IconBtn, s.Width(24), s.Height(24)).OnClick(func() {
					sidebar.ErrorMsg.Set("")
				}).Children(func() {
					ui.Icon(theme.IconClose).Style(s.Width(12), s.Height(12))
				})
			})
		})

		// Unified scrollable section: Projects + Recent Sessions
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(6, 10, 12, 10), s.Gap(16)).Children(func() {
				// 项目 section
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(0, 8), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("项目").Style(theme.TypeCaption, s.FontWeight(s.Medium))
						components.IconButton(theme.IconFolderPlus, "添加项目目录", func() {
							pickAndRun("选择项目目录", func(dir string) {
								sidebar.RegisterDirectory(dir)
							})
						})
					})

					ui.Show(func() bool {
						return len(sidebar.Groups.Get()) == 0
					}, func() {
						ui.Text(func() string {
							if sidebar.Loading.Get() {
								return "加载会话中…"
							}
							return "暂无项目"
						}).Style(theme.TypeCaption, s.Padding(4, 8))
					})

					ui.For(sidebar.Groups.Get, func(g projects.ProjectView) string { return g.Cwd }, func(g projects.ProjectView) {
						renderProjectGroup(sidebar, g, nowFn, opts.OnAfterNavigate)
					})
				})

				// 最近会话 section
				ui.Show(func() bool {
					return len(sidebar.RecentSessions.Get()) > 0
				}, func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Padding(0, 8), s.Align(s.Center)).Children(func() {
							ui.Text("最近会话").Style(theme.TypeCaption, s.FontWeight(s.Medium))
						})
						ui.For(sidebar.RecentSessions.Get, func(item state.RecentSessionItem) string {
							return item.Summary.ID
						}, func(item state.RecentSessionItem) {
							renderSessionRow(sidebar, item.Summary, nowFn, opts.OnAfterNavigate, 10)
						})
					})
				})
			})
		})

		components.SectionDivider()

		// Minimal footer: Settings only (theme moved to Settings -> 外观, diagnostics to Settings header)
		ui.Column().Style(s.Width(s.Fill), s.Padding(8, 10), s.NoShrink(true)).Children(func() {
			ui.ButtonBase().
				Label("设置").
				Style(theme.NavRow).OnClick(func() {
				if opts.OnOpenSettings != nil {
					opts.OnOpenSettings()
				}
				if opts.OnAfterNavigate != nil {
					opts.OnAfterNavigate()
				}
			}).
				Children(func() {
					ui.Icon(theme.IconSettings).Style(s.Width(16), s.Height(16), s.NoShrink(true))
					ui.Text("设置").Style(s.FontSize(14), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
					ui.Text("⌘,").Style(theme.TypeCaption, s.NoShrink(true))
				})
		})
	})
}

func renderProjectGroup(sidebar *state.SidebarState, g projects.ProjectView, nowFn func() time.Time, onAfterNav func()) {
	collapsed := sidebar.CollapsedSignal(g.Cwd)
	displayName := g.Name
	if displayName == "" {
		displayName = "未指定目录"
	}
	missing := g.Cwd != "" && !g.Exists

	ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		row := ui.Row().Group().Style(theme.NavRow, s.Padding(4, 6, 4, 8), s.Gap(4))
		if sidebar.OpenWindow != nil && g.Cwd != "" {
			c := ui.Current()
			row.ContextMenu(func(m *ui.Menu) {
				m.Item("在 Finder 中显示").OnClick(func() { components.RevealDirectory(c, g.Cwd) })
				m.Item("在新窗口打开").Disabled(missing).OnClick(func() { sidebar.OpenWindow(g.Cwd) })
				m.Item("Git 工作树…").Disabled(missing).OnClick(func() { sidebar.ShowWorktrees(g.Cwd) })
			})
		}
		row.Children(func() {
			ui.Row().
				Role(ui.RoleButton).
				Label(displayName).
				Tooltip(g.Cwd).
				Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(6)).
				OnClick(func() {
					collapsed.Update(func(v bool) bool { return !v })
				}).
				Children(func() {
					ui.Icon(theme.IconFolder).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
					ui.Text(displayName).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(theme.Colors.TextPrimary), s.SingleLine(true), s.MinWidth(0))
					if missing {
						components.StatusBadge("缺失", components.BadgeWarning)
					}
				})

			if g.Cwd != "" {
				ui.ButtonBase().
					Label("在 "+displayName+" 新建会话").
					Tooltip(func() string {
						if missing {
							return "项目目录不存在"
						}
						return "在 " + displayName + " 新建会话"
					}).
					Disabled(missing).
					Style(theme.IconBtn, s.Width(24), s.Height(24)).
					OnClick(func() {
						sidebar.NewSessionInCwd(g.Cwd)
						if onAfterNav != nil {
							onAfterNav()
						}
					}).
					Children(func() {
						ui.Icon(theme.IconPlus).Style(s.Width(14), s.Height(14))
					})
			}
		})

		ui.Show(func() bool { return !collapsed.Get() }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				if len(g.Sessions) == 0 {
					return
				}
				for _, sess := range g.Sessions {
					renderSessionRow(sidebar, sess, nowFn, onAfterNav, 26)
				}
			})
		})
	})
}

func renderSessionRow(sidebar *state.SidebarState, sess session.Summary, nowFn func() time.Time, onAfterNav func(), leftPad float32) {
	sessCopy := sess
	title := sess.Title
	if title == "" {
		title = "新会话"
	}
	relTime := compactRelTime(sess.UpdatedAt, nowFn())

	isActive := func() bool { return sidebar.ActiveSessionID.Get() == sessCopy.ID }
	buildRowMenu := func(m *ui.Menu) {
		m.Item("打开会话").OnClick(func() {
			sidebar.OpenSession(sessCopy.ID)
			if onAfterNav != nil {
				onAfterNav()
			}
		})
		m.Separator()
		busy := sidebar.IsSessionBusyPeek(sessCopy.ID)
		del := m.Item("删除会话").Danger().Disabled(busy).OnClick(func() {
			if sidebar.IsSessionBusyPeek(sessCopy.ID) {
				return
			}
			target := sessCopy
			if sidebar.RouteDelete == nil || !sidebar.RouteDelete(&target) {
				sidebar.DeleteTarget.Set(&target)
			}
		})
		if busy {
			del.Tooltip("请先中止当前运行")
		}
	}

	ui.Row().
		Group().
		ContextMenu(buildRowMenu).
		Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4), s.Dynamic(func() s.Attr {
			if isActive() {
				return s.Of(theme.NavRowSelected, s.Padding(6, 6, 6, leftPad))
			}
			return s.Of(theme.NavRow, s.Padding(6, 6, 6, leftPad))
		})).
		Children(func() {
			ui.Row().
				Role(ui.RoleButton).
				Label(title).
				Tooltip(title).
				Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(6)).
				OnClick(func() {
					sidebar.OpenSession(sessCopy.ID)
					if onAfterNav != nil {
						onAfterNav()
					}
				}).
				Children(func() {
					ui.Text(title).Style(
						s.FontSize(13.5),
						s.SingleLine(true),
						s.Grow(1),
						s.MinWidth(0),
						s.Dynamic(func() s.Attr {
							if isActive() {
								return s.Of(s.FontWeight(s.Medium), s.TextColor(theme.Colors.TextPrimary))
							}
							return s.TextColor(theme.Colors.TextSecondary)
						}),
					)

					// Strict right-side status priority: 待审批 > 冲突 > 失败 > 运行 > 时间
					ui.DynamicOn(func() sessionStatusKey {
						st := sidebar.Statuses.Get()[sessCopy.ID]
						return sessionStatusKey{
							state:       st.State,
							hasConflict: st.HasConflict,
							lastError:   st.LastError,
						}
					}, func(k sessionStatusKey) {
						switch {
						case k.state == runner.StateAwaitingApproval:
							ui.Text("待审批").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusWarning), s.NoShrink(true))
						case k.hasConflict:
							ui.Text("冲突").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusWarning), s.NoShrink(true))
						case k.lastError != "":
							ui.Text("失败").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusDanger), s.NoShrink(true))
						case k.state == runner.StateRunning || k.state == runner.StateCompacting:
							ui.Spinner().Label("运行中")
						case relTime != "":
							ui.Text(relTime).Style(theme.TypeCaption, s.NoShrink(true), theme.TabularNums)
						}
					})
				})

			// Hover / focus-within session menu (replaces permanent × delete button).
			ui.ButtonBase().
				Label("会话菜单 "+title).
				PopoverMenu(buildRowMenu).
				Style(
					theme.IconBtn,
					s.Width(22),
					s.Height(22),
					s.Opacity(0),
					s.GroupHover(s.Opacity(1)),
					s.GroupFocusWithin(s.Opacity(1)),
				).
				Children(func() {
					ui.Icon(theme.IconMoreHorizontal).Style(s.Width(14), s.Height(14))
				})
		})
}

func renderSearchDialog(sidebar *state.SidebarState, onAfterNav func()) {
	selectedIdx := ui.NewSignal(0)
	ui.Watch(sidebar.SearchQuery.Get, func(_, _ string) {
		selectedIdx.Set(0)
	})
	ui.Watch(sidebar.SearchOpen.Get, func(on, _ bool) {
		if on {
			selectedIdx.Set(0)
		}
	})

	flattenResults := func() []searchResultEntry {
		var list []searchResultEntry
		for _, g := range sidebar.FilteredGroups.Get() {
			pName := g.Name
			if pName == "" {
				pName = "未指定目录"
			}
			for _, sess := range g.Sessions {
				list = append(list, searchResultEntry{
					session:     sess,
					projectName: pName,
					projectCwd:  g.Cwd,
				})
			}
		}
		return list
	}

	ui.Dialog(sidebar.SearchOpen, func(panel ui.Element) {
		panel.Style(s.Width(520), s.MaxWidth(s.Percent(92)), s.MaxHeight(480), s.Gap(10), s.Padding(16))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(theme.IconSearch).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.TextMuted), s.NoShrink(true))
			inp := ui.TextInput(sidebar.SearchQuery).
				Placeholder("搜索项目、目录、会话标题、服务商或模型…").
				OnTextKey(func(k ui.TextKey) bool {
					results := flattenResults()
					switch k.Key {
					case ui.KeyDown:
						if len(results) > 0 {
							selectedIdx.Update(func(i int) int { return min(i+1, len(results)-1) })
						}
						return true
					case ui.KeyUp:
						selectedIdx.Update(func(i int) int { return max(i-1, 0) })
						return true
					case ui.KeyEnter:
						idx := selectedIdx.Peek()
						if idx >= 0 && idx < len(results) {
							sidebar.OpenSession(results[idx].session.ID)
							sidebar.SearchOpen.Set(false)
							if onAfterNav != nil {
								onAfterNav()
							}
						}
						return true
					case ui.KeyEscape:
						sidebar.SearchOpen.Set(false)
						return true
					}
					return false
				})
			inp.Label("搜索会话或项目").Style(s.Grow(1), s.MinWidth(0))
			ui.Show(func() bool { return sidebar.SearchQuery.Get() != "" }, func() {
				components.IconButton(theme.IconClose, "清空搜索", func() {
					sidebar.SearchQuery.Set("")
				})
			})
			components.IconButton(theme.IconClose, "关闭搜索", func() {
				sidebar.SearchOpen.Set(false)
			})
		})

		ui.Text("范围：项目名、目录路径、会话标题、服务商、模型与标识（不含消息正文）").Style(theme.TypeCaption)
		components.SectionDivider()

		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.MaxHeight(340), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				ui.Show(func() bool { return sidebar.ErrorMsg.Get() != "" }, func() {
					ui.Text(sidebar.ErrorMsg).Style(s.FontSize(13), s.TextColor(theme.Colors.StatusDanger), s.Padding(8))
				})
				ui.Show(func() bool { return len(sidebar.FilteredGroups.Get()) == 0 }, func() {
					ui.Column().Style(s.Width(s.Fill), s.Padding(24), s.Align(s.Center)).Children(func() {
						ui.Text(func() string {
							if sidebar.Loading.Get() {
								return "加载会话中…"
							}
							if sidebar.SearchQuery.Get() != "" {
								return "未找到匹配的会话或项目"
							}
							return "暂无项目或会话"
						}).Style(theme.TypeMeta)
					})
				})

				ui.DynamicOn(func() string {
					var b strings.Builder
					for _, g := range sidebar.FilteredGroups.Get() {
						b.WriteString(g.Cwd)
						b.WriteByte(':')
						for _, sess := range g.Sessions {
							b.WriteString(sess.ID)
							b.WriteByte(',')
						}
						b.WriteByte(';')
					}
					return b.String()
				}, func(_ string) {
					idx := 0
					for _, g := range projects.Search(sidebar.Groups.Peek(), sidebar.SearchQuery.Peek()) {
						pName := g.Name
						if pName == "" {
							pName = "未指定目录"
						}
						ui.Text(pName+" · "+state.ShortenPath(g.Cwd)).Style(theme.TypeCaption, s.FontWeight(s.Medium), s.Padding(6, 8, 2, 8))
						for _, sess := range g.Sessions {
							curIdx := idx
							idx++
							sessCopy := sess
							title := sess.Title
							if title == "" {
								title = "新会话"
							}
							meta := state.ShortModelName(sess.Model)
							ui.ButtonBase().
								Label(title).
								Style(s.Dynamic(func() s.Attr {
									if selectedIdx.Get() == curIdx {
										return theme.NavRowSelected
									}
									return theme.NavRow
								})).
								OnClick(func() {
									sidebar.OpenSession(sessCopy.ID)
									sidebar.SearchOpen.Set(false)
									if onAfterNav != nil {
										onAfterNav()
									}
								}).
								Children(func() {
									ui.Text(title).Style(theme.TypeLabel, s.SingleLine(true), s.Grow(1), s.MinWidth(0))
									if meta != "" {
										ui.Text(meta).Style(theme.TypeCaption, s.NoShrink(true))
									}
								})
						}
					}
				})
			})
		})
	})
}

func renderPendingDialog(sidebar *state.SidebarState, nowFn func() time.Time, onAfterNav func()) {
	ui.Dialog(sidebar.PendingOpen, func(panel ui.Element) {
		panel.Style(s.Width(520), s.MaxWidth(s.Percent(92)), s.MaxHeight(480), s.Gap(12), s.Padding(18))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Icon(theme.IconHand).Style(s.Width(17), s.Height(17), s.TextColor(theme.Colors.StatusWarning))
				ui.Text("待审批操作").Style(theme.TypeTitle)
				ui.Show(func() bool { return sidebar.PendingCount.Get() > 0 }, func() {
					ui.Row().Style(
						s.Padding(2, 7),
						s.Radius(theme.RadiusPill),
						s.Background(theme.Colors.StatusWarningBg),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
					).Children(func() {
						ui.Text(func() string {
							return fmt.Sprintf("%d", sidebar.PendingCount.Get())
						}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(theme.Colors.StatusWarning), s.NoWrap(true), theme.TabularNums)
					})
				})
			})
			components.IconButton(theme.IconClose, "关闭待处理", func() {
				sidebar.PendingOpen.Set(false)
			})
		})

		components.SectionDivider()

		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.MaxHeight(340), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.DynamicOn(func() string {
					var b strings.Builder
					for _, it := range sidebar.PendingApprovals() {
						b.WriteString(it.SessionID)
						b.WriteByte(':')
						b.WriteString(it.ApprovalID)
						b.WriteByte(';')
					}
					return b.String()
				}, func(key string) {
					if key == "" {
						ui.Column().Style(s.Width(s.Fill), s.Padding(28), s.Align(s.Center)).Children(func() {
							ui.Text("当前没有待审批的操作").Style(theme.TypeMeta)
						})
						return
					}
					for _, item := range sidebar.PendingApprovalsPeek() {
						it := item
						ui.ButtonBase().
							Label(it.SessionTitle+" "+it.ToolName).
							Style(
								s.Width(s.Fill),
								s.Padding(10, 12),
								s.Radius(theme.RadiusList),
								s.BorderWidth(1),
								s.BorderColor(theme.Colors.BorderSubtle),
								s.Background(theme.Colors.SurfaceGroup),
								s.Hover(s.Background(theme.Colors.SurfaceHover)),
								s.Direction(s.Vertical),
								s.Gap(4),
								s.Align(s.Start),
								theme.FocusRingStyle,
							).
							OnClick(func() {
								sidebar.OpenPendingApproval(it.SessionID, it.ApprovalID)
								sidebar.PendingOpen.Set(false)
								if onAfterNav != nil {
									onAfterNav()
								}
							}).
							Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
									ui.Text(it.ProjectName+" · "+it.SessionTitle).Style(theme.TypeLabel, s.SingleLine(true), s.Grow(1), s.MinWidth(0))
									components.StatusBadge(it.ToolName, components.BadgeWarning)
								})
								if it.Summary != "" {
									ui.Text(it.Summary).Style(theme.TypeMonoSmall, s.SingleLine(true))
								}
								meta := state.ShortenPath(it.WorkingDir)
								if !it.Timestamp.IsZero() {
									rt := compactRelTime(it.Timestamp, nowFn())
									if meta != "" && rt != "" {
										meta += " · " + rt
									} else if rt != "" {
										meta = rt
									}
								}
								if meta != "" {
									ui.Text(meta).Style(theme.TypeCaption, s.SingleLine(true))
								}
							})
					}
				})
			})
		})
	})
}

// RenderGlobalDialogs mounts the Delete confirmation, MissingCwd recovery,
// Search (⌘K), and global Pending Approvals dialogs once at a stable root
// container so they remain reachable when the sidebar is collapsed or hidden.
func RenderGlobalDialogs(sidebar *state.SidebarState, getWin func() *mygo.Window, opts Options) {
	c := ui.Current()
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	pickDir := opts.PickDirectory
	if pickDir == nil {
		pickDir = func(title string) (string, error) {
			var parent *mygo.Window
			if getWin != nil {
				parent = getWin()
			}
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:            parent,
				Title:             title,
				Directory:         true,
				CreateDirectories: true,
			})
			if err != nil || len(paths) == 0 {
				return "", err
			}
			return paths[0], nil
		}
	}

	var picking atomic.Bool
	var unmounted atomic.Bool
	ui.OnCleanup(func() {
		unmounted.Store(true)
	})
	pickAndRun := func(title string, onPicked func(dir string)) {
		if !picking.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer picking.Store(false)
			dir, err := pickDir(title)
			if unmounted.Load() {
				return
			}
			c.Post(func() {
				if unmounted.Load() {
					return
				}
				if err != nil {
					msg := "选择目录失败：" + err.Error()
					sidebar.ErrorMsg.Set(msg)
					c.Toast(msg)
					return
				}
				if dir == "" {
					return
				}
				onPicked(dir)
			})
		}()
	}

	deleteOpen := ui.NewSignal(false)
	var lastDeleteTarget *session.Summary
	deleteTitle := ui.NewSignal("")
	deleteMsg := ui.NewSignal("")

	ui.Watch(sidebar.DeleteTarget.Get, func(t, _ *session.Summary) {
		if t != nil {
			lastDeleteTarget = t
			name := t.Title
			if name == "" {
				name = "新会话"
			}
			projName := sidebar.ProjectNameForSession(t.ID)
			deleteTitle.Set(fmt.Sprintf("删除会话“%s”？", name))
			if projName != "" {
				deleteMsg.Set(fmt.Sprintf("项目：%s · 将删除磁盘上的会话记录，无法恢复。", projName))
			} else {
				deleteMsg.Set("将删除磁盘上的会话记录，无法恢复。")
			}
			deleteOpen.Set(true)
			return
		}
		deleteOpen.Set(false)
	})
	ui.Watch(deleteOpen.Get, func(on, prev bool) {
		if prev && !on && sidebar.DeleteTarget.Peek() != nil {
			sidebar.DeleteTarget.Set(nil)
		}
	})

	ui.AlertDialog(
		deleteOpen,
		deleteTitle,
		deleteMsg,
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "删除",
			Destructive: true,
			OnClick: func() {
				target := lastDeleteTarget
				lastDeleteTarget = nil
				sidebar.ConfirmDelete(target)
			},
		},
	)

	ui.DialogFor(sidebar.MissingCwdModal, func(prompt *state.MissingCwdPrompt, panel ui.Element) {
		panel.Style(s.Width(480), s.MaxWidth(s.Percent(92)), s.Gap(14), s.Padding(20))
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(theme.IconAlertCircle).Style(s.Width(18), s.Height(18), s.TextColor(theme.Colors.StatusWarning))
			ui.Text("项目目录不存在").Style(theme.TypeTitle)
		})
		ui.Text("该会话记录的项目目录已不存在或被移动。").Style(theme.Body)

		ui.Column().Style(s.Width(s.Fill), s.Padding(10, 12), s.Gap(4), s.Radius(theme.RadiusList), s.Background(theme.Colors.SurfaceGroup)).Children(func() {
			ui.Text("原目录").Style(theme.TypeCaption)
			ui.Text(prompt.OriginalCwd).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
		})
		if prompt.FallbackCwd != "" {
			ui.Column().Style(s.Width(s.Fill), s.Padding(10, 12), s.Gap(4), s.Radius(theme.RadiusList), s.Background(theme.Colors.SurfaceGroup)).Children(func() {
				ui.Text("继续打开将回退至").Style(theme.TypeCaption)
				ui.Text(prompt.FallbackCwd).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
			})
		}

		ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Wrap(true), s.Width(s.Fill)).Children(func() {
			components.ActionButton("取消", components.VariantSecondary, func() {
				sidebar.MissingCwdModal.Set(nil)
			})
			components.ActionButton("选择其他目录分叉…", components.VariantSecondary, func() {
				pickAndRun("选择分叉目标目录", func(dir string) {
					sidebar.ForkMissingCwd(dir)
				})
			})
			components.ActionButton("继续打开（Continue）", components.VariantPrimary, func() {
				sidebar.ContinueMissingCwd()
			})
		})
	})

	renderWorktrees(sidebar, opts.OnAfterNavigate, pickAndRun)
	renderSearchDialog(sidebar, opts.OnAfterNavigate)
	renderPendingDialog(sidebar, nowFn, opts.OnAfterNavigate)
}

func compactRelTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	default:
		return t.Format("01-02")
	}
}
