// Package workspace renders the window's project browser.
package workspace

import (
	"fmt"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/runner"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
	"path"
)

func View(f *state.Files, a *state.AppStore, back, sidebar, terminalButton func(), hidden, narrow func() bool) {
	c := ui.Current()
	bar := c.TitleBar()
	ui.Column().Style(theme.Page, s.MinWidth(0), s.Gap(8)).Children(func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Dynamic(func() s.Attr {
			pad := float32(16)
			if hidden() {
				pad = max(pad, bar.Get().Left+8)
			}
			return s.Of(s.Padding(0, 12, 0, pad), s.Height(max(theme.ToolbarHeight, bar.Get().Height)))
		})).Children(func() {
			ui.Show(hidden, func() { ui.Button("侧栏").OnClick(sidebar) })
			ui.Button("返回对话").OnClick(back)
			ui.Text("工作区").Style(s.Grow(1))
			ui.Show(func() bool { return a.Chat.SessionID.Get() != "" }, terminalButton)
			ui.Button(func() string { return fmt.Sprintf("待处理 %d", a.Sidebar.PendingCount.Get()) }).OnClick(func() { a.Sidebar.PendingOpen.Set(true) })
			ui.Show(func() bool {
				v := a.Chat.Status.Get().State
				return v == runner.StateRunning || v == runner.StateAwaitingApproval
			}, func() {
				ui.Text(func() string {
					if a.Chat.Status.Get().State == runner.StateAwaitingApproval {
						return "等待审批"
					}
					return "运行中"
				})
				ui.Button("中止").OnClick(a.Composer.AbortCurrent)
			})
		})
		ui.Text(f.Target.Dir).Style(s.Padding(0, 16)).Selectable()
		ui.Show(f.Confirm, func() {
			ui.Text("确认浏览此目录？仅用于本次浏览，不改变目录信任。")
			ui.Text(func() string {
				if p := f.Actual.Get(); p != "" {
					return "目录身份已变化，请核对实际目录：" + p
				}
				return ""
			}).Selectable()
			ui.PrimaryButton("确认浏览").OnClick(f.ConfirmRoot)
		}, func() {
			ui.Show(func() bool { return f.Message.Get() != "" }, func() { ui.Text(f.Message) })
			ui.Row().Style(s.Padding(0, 16), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Button("项目文件").Disabled(func() bool { return !f.Review.Visible.Get() }).OnClick(f.Review.FilesTab)
				ui.Button("变更").Disabled(f.Review.Visible).OnClick(func() { f.Review.Open("") })
				ui.Show(f.Review.Visible, func() {
					ui.Button("刷新变更").OnClick(f.Review.Refresh)
					ui.Text(func() string {
						if snap := f.Review.Snapshot.Get(); snap != nil {
							if snap.Head == "" {
								return snap.Branch + " · 尚无首次提交"
							}
							return snap.Branch + " · " + snap.Head[:8]
						}
						return ""
					}).Style(s.SingleLine(true), s.Grow(1))
				})
			})
			ui.Show(f.Review.Visible, func() { review(f.Review, narrow) }, func() {
				ui.Show(f.Local, func() { ui.Text("仅应用本地忽略规则，无法核对 Git 已跟踪文件。") })
				location(f, narrow)
				ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
					tree(f, narrow)
					preview(f, narrow)
				})
			})
		})
	})
}

func tree(f *state.Files, narrow func() bool) {
	ui.WatchFunc(f.Expanded.Keys, func(keys, _ []string) {
		for _, p := range keys {
			f.Load(p)
		}
	}, nil)
	ui.Column().Style(s.Dynamic(func() s.Attr {
		if narrow() {
			return s.Width(s.Fill)
		}
		return s.Width(256)
	}), s.Height(s.Fill), s.Background(theme.Colors.SurfaceGroup)).Hidden(func() bool { return narrow() && f.Preview.Get() != nil }).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Padding(8)).Children(func() { ui.Text("文件").Style(s.Grow(1)); ui.Button("刷新").OnClick(f.Refresh) })
		ui.Text(func() string { return f.FolderStatus(".") })
		ui.Tree(func() []ws.Entry { return f.Children(".") }, func(it ws.Entry) string { return it.Path }, func(it ws.Entry) []ws.Entry {
			if it.Mode.IsDir() {
				return f.Children(it.Path)
			}
			return nil
		}, func(it ws.Entry, row ui.TreeRow) {
			ui.Text(func() string {
				label := path.Base(it.Path)
				if it.Mode.IsDir() {
					if row.Expanded() {
						label += "  " + f.FolderStatus(it.Path)
					}
				} else if !it.Mode.IsRegular() {
					label += " · 链接或特殊文件"
				}
				return label
			}).Style(s.NoWrap(true))
		}).Expanded(f.Expanded).Select(f.Selected).OnActivate(func(it ws.Entry) {
			if it.Mode.IsDir() {
				f.Expanded.Toggle(it.Path)
			} else if it.Mode.IsRegular() {
				f.Read(it.Path, 0)
			}
		}).Label("项目文件").RowLabel(func(it ws.Entry) string { return it.Path + " " + it.Mode.Type().String() }).RowHeight(32).Indent(16).Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0))
	})
}
