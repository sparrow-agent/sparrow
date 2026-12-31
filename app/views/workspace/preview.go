package workspace

import (
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/sparrow-agent/sparrow/app/state"
)

func parseLocation(raw string) (string, int) {
	if i := strings.LastIndexByte(raw, ':'); i >= 0 {
		n, e := strconv.Atoi(raw[i+1:])
		if e != nil || n <= 0 {
			return raw[:i], -1
		}
		return raw[:i], n
	}
	return raw, 0
}
func location(f *state.Files, narrow func() bool) {
	input := ui.NewSignal("")
	jump := func() {
		p, n := parseLocation(input.Peek())
		if p != "" {
			f.Read(p, n)
		}
	}
	ui.Row().Style(s.Width(s.Fill), s.Padding(0, 16), s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Show(func() bool { return narrow() && f.Preview.Get() != nil }, func() { ui.Button("返回文件").OnClick(f.ReturnToTree) })
		ui.TextInput(input).Placeholder("项目相对路径，例如 core/runner/manager.go:606").OnSubmit(jump).Style(s.Grow(1), s.MinWidth(0))
		ui.Button("打开").OnClick(jump)
	})
}
func preview(f *state.Files, narrow func() bool) {
	ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Height(s.Fill), s.Padding(8), s.Gap(8)).Hidden(func() bool { return narrow() && f.Preview.Get() == nil }).Children(func() {
		ui.Dynamic(func() {
			v := f.Preview.Get()
			if v == nil {
				ui.Text("双击文件或按 Return 预览")
				return
			}
			ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Text(v.Path).Selectable().Style(s.Grow(1), s.MinWidth(0))
				ui.Button("重新读取").OnClick(func() { f.Read(v.Path, 0) })
			})
			if v.Notice != "" {
				ui.Text(v.Notice)
			}
			if v.Data == nil || v.Data.Text == "" {
				return
			}
			buf := editor.NewBuffer(v.Data.Text)
			if lang := editor.LanguageFor(v.Path); lang != nil {
				buf.SetLanguage(lang)
			}
			st := &editor.State{Buffer: buf, ReadOnly: true, LineNumbers: editor.LineNumbersOn}
			positions := f.Positions
			editor.View(st).Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Label("只读预览 " + v.Path)
			live := true
			ui.AfterFrame(func() {
				if live {
					if v.Line > 0 {
						st.GoTo(editor.Pos{Line: v.Line - 1})
					} else {
						st.SetScrollY(positions[v.Path])
					}
				}
			})
			ui.OnCleanup(func() { live = false; positions[v.Path] = st.ScrollY() })
		})
	})
}
