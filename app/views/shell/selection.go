package shell

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
)

type selection struct {
	tab   *shellTab
	text  string
	epoch uint64
}

func (p *terminalPanel) mountSelection() {
	p.pending = ui.NewSignal[*selection](nil)
	ui.DialogFor(p.pending, func(q *selection, el ui.Element) {
		el.Style(s.Width(420), s.MaxWidth(s.Percent(96)), s.Gap(12))
		ui.Text("添加到对话？").Style(theme.Title)
		ui.Text(fmt.Sprintf("%s 选区共 %d 字节，超过 8 KiB。请确认内容不含密钥等敏感信息。", q.tab.name, len(q.text)))
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Button("取消").AutoFocus().OnClick(func() { p.pending.Set(nil) })
			ui.Button("完整加入").OnClick(func() { p.pending.Set(nil); p.appendSelection(q) })
		})
	})
}

func (p *terminalPanel) offer(t *shellTab, text string) {
	if text == "" || p.disposed {
		return
	}
	q := &selection{t, text, p.app.Composer.CaptureDraftEpoch()}
	if len(text) > 8<<10 {
		p.pending.Set(q)
		return
	}
	p.appendSelection(q)
}

func (p *terminalPanel) appendSelection(q *selection) {
	g := q.tab.group
	c := p.app.Composer
	if p.disposed {
		return
	}
	if p.visible() != g || g.tabs.Peek()[g.selected.Peek()] != q.tab || c.CaptureDraftEpoch() != q.epoch || !c.AddTerminal(g.id, q.tab.name, q.text) {
		p.c.Toast("会话已切换或正在提交，请回原终端重试")
		return
	}
	p.hide(false)
	if p.toChat != nil {
		p.toChat()
	}
	p.c.Post(func() {
		if !p.disposed && p.app.Chat.SessionID.Peek() == g.id && p.visible() == nil && !p.c.FocusInOverlay() {
			c.FocusInput()
		}
	})
}
