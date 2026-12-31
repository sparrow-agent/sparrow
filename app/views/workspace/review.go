package workspace

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/gitx"
)

func review(r *state.Review, narrow func() bool) {
	ui.Show(func() bool { return r.Message.Get() != "" }, func() { ui.Text(r.Message).Style(s.Padding(8, 16)) })
	ui.Show(func() bool { return r.Snapshot.Get() != nil }, func() {
		ui.Row().Style(s.Gap(4), s.Padding(0, 12)).Children(func() {
			for m, name := range []string{"与 HEAD 对比", "已暂存", "未暂存", "未跟踪"} {
				mode := gitx.Mode(m)
				ui.Button(func() string { return fmt.Sprintf("%s (%d)", name, len(r.Rows(mode))) }).Disabled(func() bool {
					s := r.Snapshot.Get()
					return s == nil || r.Mode.Get() == mode || mode == gitx.Net && s.Head == ""
				}).OnClick(func() { r.Switch(mode) })
			}
		})
		ui.Dynamic(func() {
			mode := r.Mode.Get()
			rows := r.Rows(mode)
			ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Column().Hidden(func() bool { return narrow() && r.Path.Get() != "" }).Style(s.Height(s.Fill), s.Background(theme.Colors.SurfaceGroup), s.Dynamic(func() s.Attr {
					if narrow() {
						return s.Width(s.Fill)
					}
					return s.Width(256)
				})).Children(func() {
					if len(rows) == 0 {
						ui.Text("此组没有变更").Style(s.Padding(12))
						return
					}
					ui.List(rows, func(it gitx.File) string { return it.Path }, func(it gitx.File, _ ui.ListRow) {
						label := it.XY + "  " + it.Path
						if it.Original != "" {
							label = it.XY + "  " + it.Original + " → " + it.Path
						}
						ui.ButtonBase().Label(label).Style(s.Width(s.Fill), s.MinHeight(32), s.Padding(4, 8), theme.FocusRingStyle, s.Dynamic(func() s.Attr {
							if r.Path.Get() == it.Path {
								return s.Background(theme.Colors.SurfaceSelected)
							}
							return s.Of()
						})).OnClick(func() { r.Choose(it.Path) }).Children(func() {
							ui.Text(label).Style(s.SingleLine(true), s.MinWidth(0), s.Grow(1))
						})
					}).Label("变更文件").RowHeight(36).OnActivate(func(it gitx.File) { r.Choose(it.Path) }).Style(s.Grow(1), s.Width(s.Fill))
				})
				ui.Column().Style(s.Grow(1), s.Height(s.Fill), s.MinWidth(0), s.Padding(8), s.Gap(6)).Hidden(func() bool { return narrow() && r.Path.Get() == "" }).Children(func() {
					ui.Dynamic(func() {
						p := r.Path.Get()
						if p == "" {
							ui.Text("选择文件查看当前变更")
							return
						}
						idx := -1
						for i, it := range rows {
							if it.Path == p {
								idx = i
								break
							}
						}
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Show(narrow, func() { ui.Button("返回变更").OnClick(func() { r.SelectGroup(mode) }) })
							ui.Button("上一个").Disabled(idx <= 0).OnClick(func() {
								if idx > 0 {
									r.Choose(rows[idx-1].Path)
								}
							})
							ui.Button("下一个").Disabled(idx+1 >= len(rows)).OnClick(func() {
								if idx+1 < len(rows) {
									r.Choose(rows[idx+1].Path)
								}
							})
							ui.Button("查看文件").OnClick(r.Preview)
							ui.Show(func() bool { return !narrow() }, func() {
								ui.Button(func() string {
									if r.Unified.Get() {
										return "切换并排"
									}
									return "切换统一"
								}).OnClick(func() { r.Unified.Update(func(b bool) bool { return !b }) })
							})
						})
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
							ui.Text(p).Selectable().Style(s.Grow(1), s.MinWidth(0))
							components.CopyButton("复制路径", func() string { return p })
						})
						ui.Text(mode.String() + " · 当前状态包含其他来源的修改").Style(theme.TypeCaption)
						ui.Dynamic(func() {
							v := r.Diff.Get()
							if v == nil {
								ui.Text("正在读取差异…")
								return
							}
							if v.Warning != "" {
								ui.Text(v.Warning).Style(theme.TypeCaption)
							}
							if v.Notice != "" {
								ui.Text(v.Notice)
								return
							}
							diff(v, narrow() || r.Unified.Get())
						})
					})
				})
			})
		})
	})
}

func diff(v *gitx.Comparison, unified bool) {
	buffer := func(side gitx.Side) *editor.Buffer {
		b := editor.NewBuffer(side.Text)
		if lang := editor.LanguageFor(side.Path); lang != nil {
			b.SetLanguage(lang)
		}
		return b
	}
	d := &editor.DiffState{Old: buffer(v.Old), New: buffer(v.New), Indicators: editor.DiffClassic}
	if unified {
		d.Layout = editor.DiffUnified
	}
	editor.DiffView(d).Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Label(func() string {
		a, b := d.Stats()
		return fmt.Sprintf("只读差异，新增 %d 行，删除 %d 行", a, b)
	})
}
