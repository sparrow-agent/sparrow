package main

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
)

const p5Workers = 8

// p5ThreadsView runs 8 concurrent goroutines pushing high-frequency updates
// every 1-2ms into MyGo Signals via Context.Post (required because MyGo's
// reactive graph is single-UI-goroutine).
func p5ThreadsView(c *ui.Context) {
	running := ui.NewSignal(false)
	status := ui.NewSignal("Idle — run with `make poc-race ARGS=\"--tab=p5\"` to verify zero races.")
	uiTotal := ui.NewSignal(int64(0))
	atomicTotal := ui.NewSignal(int64(0))
	checksumMatch := ui.NewSignal("N/A")
	gorBaseline := ui.NewSignal(runtime.NumGoroutine())
	gorAfter := ui.NewSignal(0)
	logs := ui.NewSignalFunc([]string{}, nil)

	var (
		cancelMu sync.Mutex
		stopCh   chan struct{}
		wg       sync.WaitGroup
	)

	stopRun := func() {
		cancelMu.Lock()
		ch := stopCh
		stopCh = nil
		cancelMu.Unlock()
		if ch != nil {
			close(ch)
		}
	}

	ui.OnCleanup(stopRun)

	startRun := func(dur time.Duration) {
		if running.Peek() {
			return
		}
		base := runtime.NumGoroutine()
		gorBaseline.Set(base)
		gorAfter.Set(0)
		uiTotal.Set(0)
		atomicTotal.Set(0)
		checksumMatch.Set("Running...")
		logs.Set(nil)
		running.Set(true)
		status.Set(fmt.Sprintf("Running %d workers for %s (posting every 1-2ms via c.Post)...", p5Workers, dur))

		ch := make(chan struct{})
		cancelMu.Lock()
		stopCh = ch
		cancelMu.Unlock()

		var groundTruth atomic.Int64
		for id := range p5Workers {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				delay := time.Duration(1+workerID%2) * time.Millisecond
				ticker := time.NewTicker(delay)
				defer ticker.Stop()
				localCount := int64(0)
				for {
					select {
					case <-ch:
						return
					case <-ticker.C:
						localCount++
						gt := groundTruth.Add(1)
						c.Post(func() {
							uiTotal.Update(func(v int64) int64 { return v + 1 })
							if localCount%500 == 0 {
								entry := fmt.Sprintf("worker-%d reached %d (gt=%d)", workerID, localCount, gt)
								logs.Update(func(xs []string) []string {
									xs = append(xs, entry)
									if len(xs) > 12 {
										xs = xs[len(xs)-12:]
									}
									return xs
								})
							}
						})
					}
				}
			}(id)
		}

		go func() {
			timer := time.NewTimer(dur)
			defer timer.Stop()
			select {
			case <-ch:
			case <-timer.C:
				stopRun()
			}
			wg.Wait()
			gtFinal := groundTruth.Load()
			// Allow any queued c.Post callbacks to drain before verifying checksum.
			done := make(chan struct{})
			c.Post(func() {
				atomicTotal.Set(gtFinal)
				uiFinal := uiTotal.Peek()
				if uiFinal == gtFinal {
					checksumMatch.Set(fmt.Sprintf("PASS (exact match: %d == %d)", uiFinal, gtFinal))
				} else {
					checksumMatch.Set(fmt.Sprintf("MISMATCH (ui=%d, atomic=%d, diff=%d)", uiFinal, gtFinal, gtFinal-uiFinal))
				}
				running.Set(false)
				status.Set(fmt.Sprintf("Finished %s stress run. Click UI controls during run to test contention.", dur))
				close(done)
			})
			<-done
			time.Sleep(150 * time.Millisecond)
			after := runtime.NumGoroutine()
			c.Post(func() { gorAfter.Set(after) })
		}()
	}

	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(theme.MainPanel).Children(func() {
			ui.Text("P5 — Concurrency & Thread Safety Stress Test").Style(theme.Title)
			ui.Text("MyGo v1.0.0-beta.16 reactive graph is single-UI-goroutine (internal/reactive/reactive.go:29); background workers MUST marshal updates via c.Post.").Style(theme.Muted)

			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.PrimaryButton("Start 15s Quick").Disabled(running.Get).OnClick(func() { startRun(15 * time.Second) })
				ui.Button("Start 60s Full").Disabled(running.Get).OnClick(func() { startRun(60 * time.Second) })
				ui.Button("Stop").Disabled(func() bool { return !running.Get() }).OnClick(stopRun)
			})

			ui.Column().Style(theme.Card).Children(func() {
				ui.Text(status).Style(theme.Body)
				ui.Text(func() string { return fmt.Sprintf("UI Signal Counter:  %d", uiTotal.Get()) }).Style(theme.Mono)
				ui.Text(func() string { return fmt.Sprintf("Atomic Ground Truth: %d", atomicTotal.Get()) }).Style(theme.Mono)
				ui.Text(func() string { return fmt.Sprintf("Checksum Result:    %s", checksumMatch.Get()) }).Style(theme.Mono)
				ui.Text(func() string {
					return fmt.Sprintf("Goroutines: baseline=%d  current=%d  post-stop=%d",
						gorBaseline.Get(), runtime.NumGoroutine(), gorAfter.Get())
				}).Style(theme.Mono)
			})

			ui.Column().Style(theme.Card).Children(func() {
				ui.Text("Recent Worker Milestones (last 12)").Style(theme.Subtitle)
				ui.For(logs, func(line string) string { return line }, func(line string) {
					ui.Text(line).Style(theme.Mono)
				})
			})
		})
	})
}
