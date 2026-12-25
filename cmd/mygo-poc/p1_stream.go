package main

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/sparrow-agent/sparrow/app/theme"
)

type pocMessage struct {
	id   int
	mine bool
	text *ui.Signal[string]
	done *ui.Signal[bool]
}

const p1HistoryCount = 500
const p1TargetTokens = 20000

// p1StreamView loads 500 deterministic history messages (code blocks, tables,
// lists) into a virtualized ui.List and streams ~20k tokens into a trailing
// markdown.Stream at 50 tok/s (or 250 tok/s 5x stress).
func p1StreamView(c *ui.Context, metrics *metricsCollector) {
	initial := buildP1History()
	messages := ui.NewSignalFunc(initial, nil)
	status := ui.NewSignal(fmt.Sprintf("Loaded %d history messages. Click Start to stream ~%d tokens.", len(initial), p1TargetTokens))
	streaming := ui.NewSignal(false)
	sentTokens := ui.NewSignal(0)
	baselineRSS := ui.NewSignal(0.0)
	peakRSS := ui.NewSignal(0.0)
	composer := ui.NewSignal("")

	var (
		mdOpts       markdown.Options
		list         *ui.ListElement[*pocMessage, int]
		disposed     bool
		finishStatus string
		stopCh       chan struct{}
		nextID       = len(initial)
	)

	// Only the UI thread owns stopCh. Workers receive a per-run copy.
	stopStream := func() {
		if stopCh != nil {
			close(stopCh)
			stopCh = nil
		}
	}
	ui.OnCleanup(func() {
		disposed = true
		stopStream()
		metrics.endMeasurement()
	})
	// The window's AfterFrame sampler runs first, including the last layout.
	ui.AfterFrame(func() {
		if finishStatus == "" {
			return
		}
		metrics.endMeasurement()
		_, pk := metrics.currentRSSAndPeak()
		peakRSS.Set(pk)
		st := metrics.stats()
		status.Set(fmt.Sprintf("%s p95/p99/max %.1f/%.1f/%.1f ms, %d stalls ≥250ms.",
			finishStatus, st.p95MS, st.p99MS, st.maxMS, st.jankFrames))
		finishStatus = ""
		streaming.Set(false)
	})

	startStream := func(tokPerSec int) {
		if streaming.Peek() {
			return
		}
		metrics.beginMeasurement()
		base, peak := metrics.currentRSSAndPeak()
		baselineRSS.Set(base)
		peakRSS.Set(peak)
		sentTokens.Set(0)
		streaming.Set(true)

		nextID++
		reply := &pocMessage{
			id:   nextID,
			mine: false,
			text: ui.NewSignal(""),
			done: ui.NewSignal(false),
		}
		messages.Update(func(xs []*pocMessage) []*pocMessage { return append(xs, reply) })
		if list != nil && list.Valid() {
			list.ScrollTo(len(messages.Peek())-1, s.End)
		}

		tokens := buildP1TokenStream(p1TargetTokens)
		interval := time.Second / time.Duration(tokPerSec)
		status.Set(fmt.Sprintf("Streaming %d tokens at %d tok/s (~%ds). Scroll list & type below!", len(tokens), tokPerSec, len(tokens)/tokPerSec))

		ch := make(chan struct{})
		stopCh = ch
		finish := func(message string) {
			c.Post(func() {
				if disposed {
					return
				}
				stopCh = nil
				reply.done.Set(true)
				finishStatus = message
				status.Set(message) // Request a final frame even if the reply is offscreen.
			})
		}

		go func() {
			var sb strings.Builder
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for i, tok := range tokens {
				select {
				case <-ch:
					finish(fmt.Sprintf("Stopped at %d/%d tokens.", i, len(tokens)))
					return
				case <-ticker.C:
					sb.WriteString(tok)
					snapshot := sb.String()
					count := i + 1
					c.Post(func() {
						if disposed {
							return
						}
						reply.text.Set(snapshot)
						sentTokens.Set(count)
						if count%100 == 0 {
							_, pk := metrics.currentRSSAndPeak()
							peakRSS.Set(pk)
						}
						if list != nil && list.Valid() {
							n := len(messages.Peek())
							if _, last := list.Visible(); last >= n {
								list.ScrollTo(n-1, s.End)
							}
						}
					})
				}
			}
			finish(fmt.Sprintf("Completed %d tokens.", len(tokens)))
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(14), s.Gap(8)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
			ui.Column().Style(s.Gap(2)).Children(func() {
				ui.Text("P1 — 500-Message History + 20k Token Streaming Markdown").Style(theme.Title)
				ui.Text(status).Style(theme.Muted)
			})
			ui.Row().Style(s.Gap(6)).Children(func() {
				ui.PrimaryButton("Start 50 tok/s").Disabled(streaming.Get).OnClick(func() { startStream(50) })
				ui.Button("Start 5x (250 tok/s)").Disabled(streaming.Get).OnClick(func() { startStream(250) })
				ui.Button("Stop").Disabled(func() bool { return !streaming.Get() }).OnClick(stopStream)
			})
		})

		ui.Text(func() string {
			return fmt.Sprintf("Tokens: %d / %d  |  RSS baseline: %s  |  RSS peak: %s",
				sentTokens.Get(), p1TargetTokens, formatRSS(baselineRSS.Get()), formatRSS(peakRSS.Get()))
		}).Style(theme.Mono)

		list = ui.List(messages, func(m *pocMessage) int { return m.id }, func(m *pocMessage, _ ui.ListRow) {
			if m.mine {
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
					ui.Text(m.text).Selectable().Style(s.Padding(8, 12), s.Radius(10), s.Background(s.Palette.Surface), s.MaxWidth(640))
				})
				return
			}
			ui.Column().Style(s.Width(s.Fill), s.MaxWidth(820)).Children(func() {
				markdown.Stream(m.text, m.done, &mdOpts)
			})
		}).RowStyle(s.Padding(6, 12)).EstimatedRowHeight(90).Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Radius(8))

		ui.TextArea(composer).
			Lines(1, 3).
			Placeholder("Type here while scrolling during streaming to check input responsiveness…").
			Style(s.Width(s.Fill), s.MinHeight(44))
	})
}

func buildP1History() []*pocMessage {
	out := make([]*pocMessage, 0, p1HistoryCount)
	templates := []string{
		"### Go Example\n\n```go\nfunc fib(n int) int {\n\tif n <= 1 {\n\t\treturn n\n\t}\n\treturn fib(n-1) + fib(n-2)\n}\n```\n\n- Time complexity: **O(2^n)**\n- Prefer iterative DP for production.",
		"### Python & Table\n\n| Metric | Value | Note |\n|---|---:|---|\n| p50 | 4.2 ms | steady |\n| p95 | 9.8 ms | target < 16 ms |\n\n```python\ndef normalize(xs):\n    m = max(xs) or 1\n    return [x / m for x in xs]\n```",
		"### JSON Payload\n\n```json\n{\"stage\": 0, \"gate\": \"P1\", \"streaming\": true, \"items\": [1, 2, 3]}\n```\n\nNested list:\n- Outer item\n  - Inner item A\n  - Inner item B",
	}
	for i := range p1HistoryCount {
		mine := i%2 == 0
		text := fmt.Sprintf("User prompt #%d: summarize implementation details for module %d.", i+1, i%17)
		if !mine {
			text = fmt.Sprintf("**Assistant #%d**\n\n%s", i+1, templates[i%len(templates)])
		}
		out = append(out, &pocMessage{
			id:   i + 1,
			mine: mine,
			text: ui.NewSignal(text),
			done: ui.NewSignal(true),
		})
	}
	return out
}

func buildP1TokenStream(target int) []string {
	chunk := []string{
		"## ", "Streaming ", "Analysis ", "Section\n\n",
		"This ", "paragraph ", "checks ", "**bold ", "syntax** ", "and ", "`inline_code` ", "parsing.\n\n",
		"```go\n", "func ", "worker(", "ctx ", "context.Context) ", "{\n",
		"\tselect ", "{\n", "\tcase ", "<-ctx.Done():\n", "\t\treturn\n", "\t}\n", "}\n", "```\n\n",
		"| Col A ", "| Col B ", "| Col C |\n",
		"|---", "|---:", "|---|\n",
		"| fast ", "| 8.4 ms ", "| ok |\n\n",
		"- Item ", "with ", "nested ", "context\n",
		"  - Sub-item ", "check\n\n",
	}
	out := make([]string, 0, target)
	for len(out) < target {
		rem := target - len(out)
		if rem >= len(chunk) {
			out = append(out, chunk...)
		} else {
			out = append(out, chunk[:rem]...)
		}
	}
	return out
}
