package composer

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/compose"
)

type editorSnapshot struct {
	text, session, cwd string
	epoch, revision    uint64
	caret              int
}

type completionMenu struct {
	active   ui.Reader[bool]
	composer *state.ComposerState
	chat     *state.ChatState
	area     *ui.TextAreaElement
	panel    ui.Element
	snapshot editorSnapshot
	token    compose.Token
	cancel   context.CancelFunc
	rows     *ui.Signal[[]compose.Candidate]
	selected *ui.Signal[int]
}

func newCompletionMenu(cs *state.ComposerState, chat *state.ChatState) *completionMenu {
	c := ui.Current()
	m := &completionMenu{
		active: c.WindowActive(), composer: cs, chat: chat,
		rows: ui.NewSignalFunc([]compose.Candidate(nil), nil), selected: ui.NewSignal(0),
	}
	// TextSelection is not reactive. AfterFrame observes caret-only changes
	// (including mouse clicks) without a polling timer or extra idle frames.
	ui.AfterFrame(func() {
		snap := m.current()
		if snap == m.snapshot {
			return
		}
		m.close()
		m.snapshot = snap
		if snap.text == "" || !strings.ContainsAny(snap.text, "/@") {
			return
		}
		token, ok := compose.AtCursor(snap.text, snap.caret)
		if !ok {
			return
		}
		m.token = token
		ctx, cancel := context.WithCancel(context.Background())
		m.cancel = cancel
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(90 * time.Millisecond):
			}
			rows, err := cs.Candidates(ctx, snap.cwd, token)
			if ctx.Err() != nil {
				return
			}
			c.Post(func() {
				if ctx.Err() != nil || snap != m.current() {
					return
				}
				if err != nil || len(rows) == 0 {
					m.close()
					return
				}
				m.rows.Set(rows)
			})
		}()
	})
	ui.OnCleanup(func() {
		if m.cancel != nil {
			m.cancel()
		}
	})
	return m
}

func (m *completionMenu) current() editorSnapshot {
	if !m.active.Peek() || m.area == nil || !m.area.Valid() || m.area.Composing() || (!m.area.Focused() && !m.panel.FocusWithin()) {
		return editorSnapshot{}
	}
	a, b := m.area.TextSelection()
	if a != b {
		return editorSnapshot{}
	}
	return editorSnapshot{
		text: m.composer.Draft.Peek(), session: m.chat.SessionID.Peek(),
		cwd: m.composer.CompletionDir(), epoch: m.composer.CaptureDraftEpoch(),
		revision: m.composer.CompletionRevision.Peek(), caret: a,
	}
}

func (m *completionMenu) close() {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if len(m.rows.Peek()) > 0 {
		m.rows.Set(nil)
	}
	m.selected.Set(0)
}

func (m *completionMenu) accept(i int) {
	rows := m.rows.Peek()
	if i >= len(rows) || m.current() != m.snapshot {
		m.close()
		return
	}
	c, t := rows[i], m.token
	value := t.Replacement(c.Value, c.Directory, m.snapshot.text)
	m.close()
	if t.Prefix == "/" {
		m.composer.PinCommand(c)
	}
	m.area.Focus()
	m.area.ReplaceText(t.Start, t.End, value)
	pos := t.Start + utf8.RuneCountInString(value)
	if c.Directory && strings.HasSuffix(value, "\"") {
		pos--
	}
	m.area.SetTextSelection(pos, pos)
	if !c.Directory {
		m.snapshot = m.current()
	}
}

func (m *completionMenu) key(k ui.TextKey) bool {
	if k.Mods != 0 {
		return false
	}
	if k.Key == ui.KeyEscape && m.cancel != nil {
		m.close()
		return true
	}
	n := len(m.rows.Peek())
	if n == 0 {
		return false
	}
	switch k.Key {
	case ui.KeyUp:
		m.selected.Update(func(i int) int { return (i + n - 1) % n })
	case ui.KeyDown:
		m.selected.Update(func(i int) int { return (i + 1) % n })
	case ui.KeyTab, ui.KeyEnter:
		m.accept(m.selected.Peek())
	default:
		return false
	}
	return true
}

const pageSize = 4

func (m *completionMenu) turnPage(delta int) {
	n := len(m.rows.Peek())
	if n == 0 {
		return
	}
	pages := (n + pageSize - 1) / pageSize
	m.selected.Set((m.selected.Peek()/pageSize + delta + pages) % pages * pageSize)
	m.area.Focus()
}

func (m *completionMenu) render() {
	ui.Show(func() bool { return len(m.rows.Get()) > 0 }, func() {
		m.panel = ui.Column().Style(s.Width(s.Fill), s.Background(theme.Colors.SurfaceGroup), s.Padding(4), s.Radius(theme.RadiusList))
		m.panel.Children(func() {
			ui.DynamicOn(func() int { return m.selected.Get() / pageSize }, func(page int) {
				rows := m.rows.Peek()
				if len(rows) > pageSize {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
						ui.Text(fmt.Sprintf("第 %d / %d 页 · ↑↓ 选择 · Tab 补全", page+1, (len(rows)+pageSize-1)/pageSize)).Style(theme.TypeCaption, s.Grow(1), s.SingleLine(true))
						components.IconButton(theme.IconArrowUp, "上一页候选", func() { m.turnPage(-1) })
						components.IconButton(theme.IconChevronDown, "下一页候选", func() { m.turnPage(1) })
					})
				}
				for i := page * pageSize; i < min(len(rows), (page+1)*pageSize); i++ {
					row := rows[i]
					name := m.token.Prefix + row.Value
					label := name + " " + row.Detail
					ui.ButtonBase().Label(label).Tooltip(label).OnClick(func() { m.accept(i) }).
						Style(s.Width(s.Fill), s.MinHeight(32), s.Align(s.Center), s.Gap(6), s.Padding(4, 8), s.Radius(theme.RadiusList), theme.FocusRingStyle,
							s.Dynamic(func() s.Attr {
								if m.selected.Get() == i {
									return s.Background(theme.Colors.SurfaceSelected)
								}
								return s.Background(theme.Colors.SurfaceGroup)
							}), s.Hover(s.Background(theme.Colors.SurfaceHover))).
						Children(func() {
							ui.Text(func() string {
								if m.selected.Get() == i {
									return "›"
								}
								return ""
							}).Style(s.Width(12), s.TextColor(theme.Colors.ActionPrimary))
							ui.Text(name).Style(theme.TypeLabel, s.Grow(1), s.MinWidth(0), s.SingleLine(true))
							ui.Text(row.Detail).Style(theme.TypeCaption, s.MaxWidth(s.Percent(48)), s.SingleLine(true))
						})
				}
			})
		})
	})
}

func commandDialogs(cs *state.ComposerState) {
	ui.DialogFor(cs.CommandDialog, func(d *state.CommandDialog, panel ui.Element) {
		panel.Style(s.Width(440), s.MaxWidth(s.Percent(92)), s.Gap(12), s.Padding(20))
		if d.Name == "help" {
			ui.Text("输入帮助").Style(theme.TypeTitle)
			ui.Text("/new 新建会话    /model 选择模型    /think 思考等级\n/compact 压缩会话（可能调用模型）\n/名称 参数  调用 Skill 或模板，项目资源需要目录信任。").Style(theme.Body)
			ui.Text("用 @文件、@/绝对路径、@~/路径 或 @\"含空格的路径\" 引用。文件和目录仅发送路径提示，图片会随消息上传。").Style(theme.Body)
			ui.Text("↑↓ 选择，Tab 或 Return 补全，Esc 关闭。用 // 发送字面斜杠。").Style(theme.TypeCaption)
			components.ActionButton("关闭", components.VariantSecondary, func() { cs.CommandDialog.Set(nil) })
			return
		}
		var value *ui.Signal[string]
		if d.Name == "model" {
			ui.Text("选择模型").Style(theme.TypeTitle)
			value = ui.NewSignal(cs.SelectedModel.Peek())
			ui.Select(value, cs.ModelOptionLabels.Get).Label("命令选择模型").Style(s.Width(s.Fill))
		} else {
			ui.Text("选择思考等级").Style(theme.TypeTitle)
			value = ui.NewSignal(cs.SelectedThinking.Peek())
			ui.Select(value, state.ThinkingLevels).Label("命令选择思考等级").Style(s.Width(s.Fill))
		}
		ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
			components.ActionButton("取消", components.VariantSecondary, func() { cs.CommandDialog.Set(nil) })
			components.ActionButton("应用", components.VariantPrimary, func() { cs.ChooseCommandOption(value.Peek()) })
		})
	})
}
