// Package sidebar renders the project-grouped session list, search bar,
// directory creation flow, deletion confirmation, missing-cwd modal, theme
// selector, and diagnostics trigger.
package sidebar

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// Options configures host integrations for the sidebar view.
type Options struct {
	// PickDirectory opens a native directory chooser off the UI thread and
	// returns "" when canceled. When nil, mygo.Dialog.Open is used.
	PickDirectory func(title string) (string, error)
	// OnOpenDiagnostics opens the Stage 0 environment diagnostics dialog.
	OnOpenDiagnostics func()
	// OnOpenSettings switches the main workspace pane to the Settings center.
	OnOpenSettings func()
	// SettingsActive reports whether the Settings pane is currently visible.
	SettingsActive func() bool
	// ApplyTheme applies the chosen theme mode. When nil, theme.Apply is used.
	ApplyTheme func(mode theme.Mode, modeSig *ui.Signal[theme.Mode])
	// Now overrides time.Now for deterministic relative-time rendering in tests.
	Now func() time.Time
}

type sessionStatusKey struct {
	state       runner.RunState
	hasConflict bool
}

// View renders the left-hand project and session sidebar.
func View(sidebar *state.SidebarState, getWin func() *mygo.Window, opts Options) {
	c := ui.Current()
	sidebar.Bind(c)

	mode := ui.NewSignal(theme.CurrentMode())
	applyTheme := opts.ApplyTheme
	if applyTheme == nil {
		applyTheme = theme.Apply
	}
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

	// AlertDialog sets open=false before invoking OnClick, so track the latest
	// non-nil DeleteTarget independently to avoid racing with the Watch reset.
	deleteOpen := ui.NewSignal(false)
	var lastDeleteTarget *session.Summary
	deleteTitle := ui.NewSignal("")

	ui.Watch(sidebar.DeleteTarget.Get, func(t, _ *session.Summary) {
		if t != nil {
			lastDeleteTarget = t
			name := t.Title
			if name == "" {
				name = "新会话"
			}
			deleteTitle.Set(fmt.Sprintf("删除会话“%s”？", name))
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
		"删除后无法恢复磁盘上的会话记录。",
		ui.AlertButton{Label: "Cancel"},
		ui.AlertButton{
			Label:       "Delete",
			Destructive: true,
			OnClick: func() {
				target := lastDeleteTarget
				lastDeleteTarget = nil
				sidebar.ConfirmDelete(target)
			},
		},
	)

	ui.DialogFor(sidebar.MissingCwdModal, func(prompt *state.MissingCwdPrompt, panel ui.Element) {
		panel.Style(s.Gap(12), s.MaxWidth(460))
		ui.Text("项目目录不存在").Style(theme.Subtitle)
		ui.Text("该会话记录的项目目录已不存在或被移动。").Style(theme.Body)
		ui.Text(prompt.OriginalCwd).Selectable().Style(theme.Mono)
		ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Wrap(true), s.Width(s.Fill)).Children(func() {
			ui.Button("取消").OnClick(func() {
				sidebar.MissingCwdModal.Set(nil)
			})
			ui.Button("Fork 到新目录…").OnClick(func() {
				pickAndRun("选择 Fork 目标目录", func(dir string) {
					sidebar.ForkMissingCwd(dir)
				})
			})
			ui.PrimaryButton("继续打开（Continue）").OnClick(func() {
				sidebar.ContinueMissingCwd()
			})
		})
	})

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Surface),
		s.Padding(12),
		s.Gap(10),
	).Children(func() {
		// TopBar
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.NoShrink(true)).Children(func() {
			ui.Text("Sparrow").Style(theme.Title)
			ui.PrimaryButton("新建会话").OnClick(func() {
				pickAndRun("选择项目目录", func(dir string) {
					sidebar.NewSessionInCwd(dir)
				})
			})
		})

		// SearchBox
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
			ui.TextInput(sidebar.SearchQuery).
				Placeholder("搜索会话或项目…").
				Label("搜索会话或项目").
				Style(s.Grow(1), s.MinWidth(0))
			ui.Show(func() bool { return sidebar.SearchQuery.Get() != "" }, func() {
				ui.Button("×").
					Label("清空搜索").
					Tooltip("清空搜索").
					OnClick(func() {
						sidebar.SearchQuery.Set("")
					})
			})
		})

		// Inline error notice
		ui.Show(func() bool { return sidebar.ErrorMsg.Get() != "" }, func() {
			ui.Row().Style(theme.BannerError, s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(func() {
				ui.Text(sidebar.ErrorMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.Grow(1), s.MinWidth(0))
				ui.Button("×").Label("关闭错误提示").OnClick(func() {
					sidebar.ErrorMsg.Set("")
				})
			})
		})

		// GroupScroll
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Show(func() bool {
					return len(sidebar.FilteredGroups.Get()) == 0
				}, func() {
					ui.Column().Style(s.Width(s.Fill), s.Padding(12), s.Gap(4), s.Align(s.Center)).Children(func() {
						ui.Text(func() string {
							if sidebar.Loading.Get() {
								return "加载会话中…"
							}
							if sidebar.SearchQuery.Get() != "" {
								return "未找到匹配的会话或项目"
							}
							return "暂无项目或会话"
						}).Style(theme.Muted)
					})
				})

				ui.For(sidebar.FilteredGroups.Get, func(g projects.ProjectView) string { return g.Cwd }, func(g projects.ProjectView) {
					renderProjectGroup(sidebar, g, nowFn)
				})
			})
		})

		ui.Box().Style(theme.Rule)

		// Footer
		ui.Column().Style(s.Width(s.Fill), s.Gap(6), s.NoShrink(true)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(4), s.Wrap(true), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Row().Style(s.Gap(4), s.NoShrink(true)).Children(func() {
					ui.Button("Light").
						Style(s.Dynamic(func() s.Attr {
							if mode.Get() == theme.ModeLight {
								return s.Background(s.Palette.Selection)
							}
							return s.Of()
						})).
						OnClick(func() { applyTheme(theme.ModeLight, mode) })
					ui.Button("Dark").
						Style(s.Dynamic(func() s.Attr {
							if mode.Get() == theme.ModeDark {
								return s.Background(s.Palette.Selection)
							}
							return s.Of()
						})).
						OnClick(func() { applyTheme(theme.ModeDark, mode) })
					ui.Button("System").
						Style(s.Dynamic(func() s.Attr {
							if mode.Get() == theme.ModeSystem {
								return s.Background(s.Palette.Selection)
							}
							return s.Of()
						})).
						OnClick(func() { applyTheme(theme.ModeSystem, mode) })
				})
				ui.Row().Style(s.Gap(4), s.NoShrink(true)).Children(func() {
					ui.Button("设置").
						Style(s.Dynamic(func() s.Attr {
							if opts.SettingsActive != nil && opts.SettingsActive() {
								return s.Background(s.Palette.Selection)
							}
							return s.Of()
						})).
						OnClick(func() {
							if opts.OnOpenSettings != nil {
								opts.OnOpenSettings()
							}
						})
					ui.Button("环境诊断").OnClick(func() {
						if opts.OnOpenDiagnostics != nil {
							opts.OnOpenDiagnostics()
						}
					})
				})
			})
		})
	})
}

func renderProjectGroup(sidebar *state.SidebarState, g projects.ProjectView, nowFn func() time.Time) {
	collapsed := sidebar.CollapsedSignal(g.Cwd)
	displayName := g.Name
	if displayName == "" {
		displayName = "未指定目录"
	}
	missing := g.Cwd != "" && !g.Exists

	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		// GroupHeader
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4), s.Padding(2, 4)).Children(func() {
			ui.Row().
				Role(ui.RoleButton).
				Label(displayName).
				Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(4)).
				OnClick(func() {
					collapsed.Update(func(v bool) bool { return !v })
				}).
				Children(func() {
					ui.Text(func() string {
						if collapsed.Get() {
							return "▸"
						}
						return "▾"
					}).Style(theme.Muted, s.NoShrink(true))
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Overflow(s.ClipX)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
							ui.Text(displayName).Style(theme.Subtitle, s.FontSize(13), s.SingleLine(true), s.MinWidth(0))
							if missing {
								ui.Text("缺失").Style(s.FontSize(10), s.TextColor(s.Palette.Warning), s.NoShrink(true))
							}
						})
						if g.Cwd != "" {
							ui.Text(state.ShortenPath(g.Cwd)).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
						}
					})
				})

			if g.Cwd != "" {
				ui.Button("+").
					Label("在 " + displayName + " 新建会话").
					Style(s.NoShrink(true)).
					Tooltip(func() string {
						if missing {
							return "项目目录不存在"
						}
						return "在 " + displayName + " 新建会话"
					}).
					Disabled(missing).
					OnClick(func() {
						sidebar.NewSessionInCwd(g.Cwd)
					})
			}
		})

		// Session rows
		ui.Show(func() bool { return !collapsed.Get() }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(0, 0, 0, 12), s.Gap(2)).Children(func() {
				if len(g.Sessions) == 0 {
					ui.Text("暂无会话").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.Padding(4, 8))
					return
				}
				for _, sess := range g.Sessions {
					renderSessionRow(sidebar, sess, nowFn)
				}
			})
		})
	})
}

func renderSessionRow(sidebar *state.SidebarState, sess session.Summary, nowFn func() time.Time) {
	sessCopy := sess
	title := sess.Title
	if title == "" {
		title = "新会话"
	}
	relTime := state.FormatRelativeTime(sess.UpdatedAt, nowFn())
	shortModel := state.ShortModelName(sess.Model)
	meta := relTime
	if shortModel != "" {
		if meta != "" {
			meta += " · " + shortModel
		} else {
			meta = shortModel
		}
	}

	isActive := func() bool { return sidebar.ActiveSessionID.Get() == sessCopy.ID }
	isBusy := func() bool { return sidebar.IsSessionBusy(sessCopy.ID) }

	ui.Row().
		Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4), s.Dynamic(func() s.Attr {
			if isActive() {
				return theme.SidebarItemActive
			}
			return theme.SidebarItem
		})).
		Children(func() {
			ui.Column().
				Role(ui.RoleButton).
				Label(title).
				Style(s.Grow(1), s.MinWidth(0), s.Overflow(s.ClipX), s.Gap(2)).
				OnClick(func() {
					sidebar.OpenSession(sessCopy.ID)
				}).
				Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Text(title).Style(theme.Body, s.SingleLine(true), s.Grow(1), s.MinWidth(0))
						ui.DynamicOn(func() sessionStatusKey {
							st := sidebar.Statuses.Get()[sessCopy.ID]
							return sessionStatusKey{state: st.State, hasConflict: st.HasConflict}
						}, func(k sessionStatusKey) {
							switch k.state {
							case runner.StateRunning, runner.StateCompacting:
								ui.Spinner().Label("运行中")
							case runner.StateAwaitingApproval:
								ui.Text("待审批").Style(
									s.FontSize(10),
									s.FontWeight(s.Semibold),
									s.TextColor(s.Palette.Warning),
									s.NoShrink(true),
								)
							}
							if k.hasConflict {
								ui.Text("冲突").Style(
									s.FontSize(10),
									s.TextColor(s.Palette.Warning),
									s.NoShrink(true),
								)
							}
						})
					})
					if meta != "" {
						ui.Text(meta).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
					}
				})

			ui.Button("×").
				Label("删除会话 " + sessCopy.ID).
				Style(s.NoShrink(true)).
				Tooltip(func() string {
					if isBusy() {
						return "请先中止当前运行"
					}
					return "删除会话"
				}).
				Disabled(isBusy).
				OnClick(func() {
					if sidebar.IsSessionBusyPeek(sessCopy.ID) {
						return
					}
					target := sessCopy
					sidebar.DeleteTarget.Set(&target)
				})
		})
}
