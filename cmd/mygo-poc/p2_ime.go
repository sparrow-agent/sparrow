package main

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
)

type sentMsg struct {
	id   int
	text string
	at   string
}

// p2IMEView simulates a real chat page with scrollable history above and a
// bottom-anchored multi-line TextArea to stress-test macOS IME candidate
// positioning, Enter/Shift+Enter handling, file drop, and image paste.
func p2IMEView(c *ui.Context) {
	draft := ui.NewSignal("")
	sent := ui.NewSignalFunc([]sentMsg{}, nil)
	attachments := ui.NewSignalFunc([]string{}, nil)
	lastEvent := ui.NewSignal("Type Chinese with system Pinyin and a 3rd-party IME. Drop PNG/JPG or paste screenshot (Cmd+V).")
	nextID := 0

	var area *ui.TextAreaElement
	composing := ui.NewSignal(false)
	ui.AfterFrame(func() {
		if area != nil {
			composing.Set(area.Composing())
		}
	})

	send := func(raw string) {
		text := strings.TrimSpace(raw)
		if text == "" {
			return
		}
		nextID++
		msg := sentMsg{id: nextID, text: text, at: time.Now().Format("15:04:05")}
		sent.Update(func(xs []sentMsg) []sentMsg { return append(xs, msg) })
		lastEvent.Set(fmt.Sprintf("Sent message #%d (%d chars)", msg.id, len([]rune(text))))
	}

	addAttachment := func(note string) {
		attachments.Update(func(xs []string) []string {
			return append(xs, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), note))
		})
		lastEvent.Set(note)
	}

	history := make([]string, 30)
	for i := range history {
		history[i] = fmt.Sprintf("Placeholder history message #%02d — scroll down and test IME candidate window right at the bottom composer.", i+1)
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16), s.Gap(10)).Children(func() {
		ui.Text("P2 — Chinese IME, Shortcuts & Attachments").Style(theme.Title)
		ui.Text(lastEvent).Style(theme.Muted)

		// Scrollable history area pushes composer to bottom like a real chat window.
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Radius(8)).Children(func() {
			ui.Column().Style(s.Padding(12), s.Gap(8)).Children(func() {
				for _, line := range history {
					ui.Text(line).Style(theme.Muted)
				}
				ui.Box().Style(theme.Rule)
				ui.Text("Sent messages:").Style(theme.Subtitle)
				ui.For(sent, func(m sentMsg) int { return m.id }, func(m sentMsg) {
					ui.Column().Style(theme.Card).Children(func() {
						ui.Textf("#%d · %s", m.id, m.at).Style(theme.Muted)
						ui.Text(m.text).Selectable().Style(theme.Body)
					})
				})
				ui.Text("Attachments / Drop / Paste log:").Style(theme.Subtitle)
				ui.For(attachments, func(a string) string { return a }, func(a string) {
					ui.Text(a).Selectable().Style(theme.Mono)
				})
			})
		})

		// Drop zone wrapping the bottom composer.
		ui.Column().
			Style(theme.Card, s.Width(s.Fill)).
			OnFileDrop(func(files []string) {
				addAttachment(fmt.Sprintf("OnFileDrop: %d file(s): %s", len(files), strings.Join(files, ", ")))
			}).
			Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
					ui.Text("Composer (Enter=Send, Shift+Enter=Newline, Cmd+V=Paste Image/Text, Drop PNG/JPG here)").Style(theme.Muted)
					ui.Text(func() string {
						if composing.Get() {
							return "IME: COMPOSING"
						}
						return "IME: idle"
					}).Style(theme.Mono)
				})

				area = ui.TextArea(draft).
					Lines(2, 6).
					Placeholder("输入中文测试候选窗定位，组字期间按 Enter 不应误发送…").
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key != ui.KeyEnter || k.Mods != 0 {
							return false
						}
						send(k.Text())
						k.SetText("")
						return true
					}).
					OnPaste(func(text string) bool {
						if text != "" {
							lastEvent.Set(fmt.Sprintf("OnPaste text (%d bytes) — allowing default insert", len(text)))
							return false
						}
						cb := c.Clipboard()
						formats := cb.Formats()
						if b, err := cb.Data(transfer.PNG).Read(transfer.PNG); err == nil && len(b) > 0 {
							addAttachment(fmt.Sprintf("OnPaste image/png: %d bytes (formats=%v)", len(b), formats))
							return true
						}
						addAttachment(fmt.Sprintf("OnPaste empty text; clipboard formats=%v", formats))
						return false
					})
				area.Label("IME test composer").Style(s.Width(s.Fill), s.MinHeight(64), s.MaxHeight(160))

				ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
					ui.Button("Clear Logs").OnClick(func() {
						sent.Set(nil)
						attachments.Set(nil)
						lastEvent.Set("Cleared.")
					})
					ui.PrimaryButton("Send").OnClick(func() {
						send(draft.Peek())
						draft.Set("")
					})
				})
			})
	})
}
