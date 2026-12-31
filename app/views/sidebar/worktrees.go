package sidebar

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/gitx"
)

func renderWorktrees(sb *state.SidebarState, after func()) {
	ui.DialogFor(sb.Trees, func(d *state.WorktreeDialog, panel ui.Element) {
		panel.Style(s.Width(620), s.MaxWidth(s.Percent(92)), s.MaxHeight(s.Percent(85)), s.Padding(18), s.Gap(10))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text("Git 工作树").Style(theme.TypeTitle, s.Grow(1))
			ui.Button("刷新").Disabled(d.Busy).OnClick(func() { sb.ShowWorktrees(d.Source) })
			ui.Button("关闭").OnClick(func() { sb.Trees.Set(nil) })
		})
		ui.Show(d.Busy.Get, func() { ui.Text("正在核对工作树…") })
		ui.Show(func() bool { return d.Error.Get() != "" }, func() { ui.Text(d.Error.Get).Style(s.TextColor(s.Palette.Danger)) })
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.MaxHeight(380)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Dynamic(func() {
					list := d.List.Get()
					if list == nil {
						return
					}
					if list.Prefix != "" {
						ui.Text("当前项目仅包含 " + d.Source + "。打开后将使用所选工作树的完整目录。").Style(s.TextColor(s.Palette.Warning))
					}
					ui.Text("源仓库 " + list.Root).Style(theme.TypeMeta)
					groups := sb.Groups.Get()
					for _, t := range list.Trees {
						ui.Column().Style(s.Width(s.Fill), s.Padding(10), s.Gap(5), s.Background(s.Palette.Surface), s.Radius(8)).Children(func() {
							ui.Text(treeLabel(t))
							if t.Unavailable != "" {
								ui.Text(fmt.Sprintf("%q · %s", t.Path, t.Unavailable))
								return
							}
							ui.Text(t.Path)
							ui.Button("在新窗口新建草稿").Disabled(d.Busy).OnClick(func() { sb.OpenWorktree(d, t, "", nil) })
							for _, g := range groups {
								if g.Cwd != t.Path {
									continue
								}
								for _, sess := range g.Sessions {
									if sess.Cwd != t.Path {
										continue
									}
									title := sess.Title
									if title == "" {
										title = sess.ID
									}
									ui.Button("打开会话 · " + title).Disabled(d.Busy).OnClick(func() { sb.OpenWorktree(d, t, sess.ID, after) })
								}
							}
						})
					}
				})
			})
		})
	})
}

func treeLabel(t gitx.Worktree) string {
	var parts []string
	if t.Main {
		parts = append(parts, "主工作树")
	}
	if t.Detached {
		parts = append(parts, "分离 HEAD")
	} else if t.Branch != "" {
		parts = append(parts, "Git 分支 "+t.Branch)
	}
	if t.Head != "" {
		h := t.Head[:min(12, len(t.Head))]
		if strings.Trim(t.Head, "0") == "" {
			h = "尚无提交"
		}
		parts = append(parts, h)
	}
	if t.Locked {
		parts = append(parts, "已锁定 "+t.LockReason)
	}
	if t.Prunable {
		parts = append(parts, "可清理 "+t.PruneReason)
	}
	return strings.Join(parts, " · ")
}
