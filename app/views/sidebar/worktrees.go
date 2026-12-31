package sidebar

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/gitx"
)

func renderWorktrees(sb *state.SidebarState, after func(), pick func(string, func(string))) {
	ui.DialogFor(sb.Trees, func(d *state.WorktreeDialog, panel ui.Element) {
		panel.Style(s.Width(620), s.MaxWidth(s.Percent(92)), s.MaxHeight(s.Percent(85)), s.Padding(18), s.Gap(10))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text("Git 工作树").Style(theme.TypeTitle, s.Grow(1))
			ui.Button("刷新").Disabled(d.Busy).OnClick(func() { sb.ShowWorktrees(d.Source) })
			ui.Button("关闭").OnClick(func() { sb.Trees.Set(nil) })
		})
		ui.Show(d.Busy.Get, func() {
			ui.Text(func() string {
				if d.Removal.Get() != nil {
					return "正在复核并移除工作树…"
				}
				if d.Plan.Get() != nil {
					return "正在创建 Git 工作树并检出文件…"
				}
				return "正在核对工作树…"
			})
		})
		ui.Show(func() bool { return d.Error.Get() != "" }, func() { ui.Text(d.Error.Get).Style(s.TextColor(s.Palette.Danger)) })
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.MaxHeight(380)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Dynamic(func() {
					list := d.List.Get()
					if list == nil {
						return
					}
					if d.Repair.Get() != nil {
						ui.Button("重试清理本地登记").Disabled(d.Busy).OnClick(func() { sb.RepairTree(d) })
						return
					}
					if plan := d.Removal.Get(); plan != nil {
						t := plan.Tree()
						ui.Text("移除 Git 工作树？").Style(theme.TypeTitle)
						ui.Text(t.Path)
						ui.Text("Git 分支 " + t.Branch)
						ui.Text("将删除整个工作树目录。Git 分支和历史会话保留，重新打开历史时需要处理目录缺失。").Style(s.TextColor(s.Palette.Danger))
						ui.Text("请先停止外部编辑器和命令行写入。Sparrow 无法阻止其他进程修改目录。")
						ui.Button("取消").Disabled(d.Busy).OnClick(func() { d.Removal.Set(nil) })
						components.ActionButton("确认移除工作树", components.VariantDanger, func() { sb.RemoveTree(d) }).Disabled(d.Busy)
						return
					}
					if list.Prefix != "" {
						ui.Text("当前项目仅包含 " + d.Source + "。打开后将使用所选工作树的完整目录。").Style(s.TextColor(s.Palette.Warning))
					}
					ui.Text("源仓库 " + list.Root).Style(theme.TypeMeta)
					if d.Creating.Get() {
						renderCreation(sb, d, pick)
						return
					}
					ui.Button("新建 Git 工作树…").Disabled(d.Busy).OnClick(func() { d.Error.Set(""); d.Creating.Set(true) })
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
							if _, ok := d.Managed[t.Path]; ok && sb.WindowUses != nil {
								ui.Button("检查并移除工作树…").Disabled(d.Busy).OnClick(func() { sb.InspectTree(d, t) })
							} else if !t.Main && t.Path != list.Root {
								ui.Text("仅可移除来源已核实、未锁定且关联分支的附加工作树").Style(theme.TypeMeta)
							}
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

func renderCreation(sb *state.SidebarState, d *state.WorktreeDialog, pick func(string, func(string))) {
	if plan := d.Plan.Get(); plan != nil {
		ui.Text("基准提交 " + plan.Head())
		ui.Text("新 Git 分支 " + plan.Branch())
		ui.Text("目标目录 " + plan.Path())
		ui.Text("只检出基准提交。源目录未提交的改动、未跟踪和被忽略的文件不会复制。工作树共享 Git 对象与引用。").Style(s.TextColor(s.Palette.Warning))
		ui.Button("取消").Disabled(d.Busy).OnClick(func() { d.Plan.Set(nil) })
		ui.PrimaryButton("创建并在新窗口打开").Disabled(d.Busy).OnClick(func() { sb.CreateTree(d) })
		return
	}
	ui.Text("从当前 HEAD 新建 Git 分支")
	ui.TextInput(d.Branch).Placeholder("新 Git 分支名").Disabled(d.Busy)
	ui.Button("选择仓库外的父目录…").Disabled(d.Busy).OnClick(func() {
		pick("选择父目录", func(p string) {
			if sb.Trees.Peek() == d && !d.Busy.Peek() && d.Plan.Peek() == nil {
				d.Parent.Set(p)
			}
		})
	})
	ui.Text(d.Parent.Get)
	ui.TextInput(d.Name).Placeholder("新目录名").Disabled(d.Busy)
	ui.Button("返回列表").Disabled(d.Busy).OnClick(func() { d.Error.Set(""); d.Creating.Set(false) })
	ui.Button("核对创建信息").Disabled(d.Busy).OnClick(func() { sb.PlanTree(d) })
}
