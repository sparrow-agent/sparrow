package main

import (
	"context"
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

type p5Config struct {
	workers      int
	logEvery     int64
	baseInterval time.Duration
	postStopWait time.Duration
}

func defaultP5Config() p5Config {
	return p5Config{
		workers:      p5Workers,
		logEvery:     500,
		baseInterval: time.Millisecond,
		postStopWait: 150 * time.Millisecond,
	}
}

// p5Controller manages worker runs and view lifecycle independently so the
// real worker logic is testable under `go test -race`.
type p5Controller struct {
	c   *ui.Context
	cfg p5Config

	running       *ui.Signal[bool]
	status        *ui.Signal[string]
	uiTotal       *ui.Signal[int64]
	atomicTotal   *ui.Signal[int64]
	checksumMatch *ui.Signal[string]
	gorBaseline   *ui.Signal[int]
	gorAfter      *ui.Signal[int]
	logs          *ui.Signal[[]string]

	viewCtx    context.Context
	viewCancel context.CancelFunc

	// UI-thread only. Canceling workers still lets their queued updates drain.
	runGen    uint64
	cancelRun context.CancelFunc
}

func newP5Controller(c *ui.Context, cfg p5Config) *p5Controller {
	if cfg.workers <= 0 {
		cfg.workers = p5Workers
	}
	if cfg.logEvery <= 0 {
		cfg.logEvery = 500
	}
	if cfg.baseInterval <= 0 {
		cfg.baseInterval = time.Millisecond
	}
	if cfg.postStopWait <= 0 {
		cfg.postStopWait = 150 * time.Millisecond
	}
	viewCtx, viewCancel := context.WithCancel(context.Background())
	return &p5Controller{
		c:             c,
		cfg:           cfg,
		running:       ui.NewSignal(false),
		status:        ui.NewSignal("Idle — run with `make poc-race ARGS=\"--tab=p5\"` to verify zero races."),
		uiTotal:       ui.NewSignal(int64(0)),
		atomicTotal:   ui.NewSignal(int64(0)),
		checksumMatch: ui.NewSignal("N/A"),
		gorBaseline:   ui.NewSignal(runtime.NumGoroutine()),
		gorAfter:      ui.NewSignal(0),
		logs:          ui.NewSignalFunc([]string{}, nil),
		viewCtx:       viewCtx,
		viewCancel:    viewCancel,
	}
}

func (ctrl *p5Controller) isCurrentRun(gen uint64) bool {
	return ctrl.viewCtx.Err() == nil && ctrl.runGen == gen
}

func (ctrl *p5Controller) stopRun() {
	if ctrl.cancelRun != nil {
		ctrl.cancelRun()
		ctrl.cancelRun = nil
	}
}

func (ctrl *p5Controller) dispose() {
	ctrl.viewCancel()
}

func (ctrl *p5Controller) startRun(dur time.Duration) <-chan struct{} {
	doneCh := make(chan struct{})
	if ctrl.viewCtx.Err() != nil {
		close(doneCh)
		return doneCh
	}

	ctrl.stopRun()
	ctrl.runGen++
	gen := ctrl.runGen
	runCtx, cancel := context.WithTimeout(ctrl.viewCtx, dur)
	ctrl.cancelRun = cancel

	base := runtime.NumGoroutine()
	ctrl.gorBaseline.Set(base)
	ctrl.gorAfter.Set(0)
	ctrl.uiTotal.Set(0)
	ctrl.atomicTotal.Set(0)
	ctrl.checksumMatch.Set("Running...")
	ctrl.logs.Set(nil)
	ctrl.running.Set(true)
	ctrl.status.Set(fmt.Sprintf("Running %d workers for %s (posting every 1-2ms via c.Post)...", ctrl.cfg.workers, dur))

	var (
		groundTruth atomic.Int64
		wg          sync.WaitGroup
	)
	logEvery := ctrl.cfg.logEvery
	baseInterval := ctrl.cfg.baseInterval
	for id := range ctrl.cfg.workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			delay := time.Duration(1+workerID%2) * baseInterval
			ticker := time.NewTicker(delay)
			defer ticker.Stop()
			var localCount int64
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					localCount++
					// Freeze per-tick values before handing the closure to the UI goroutine.
					count := localCount
					gt := groundTruth.Add(1)
					ctrl.c.Post(func() {
						if !ctrl.isCurrentRun(gen) {
							return
						}
						ctrl.uiTotal.Update(func(v int64) int64 { return v + 1 })
						if count%logEvery == 0 {
							entry := fmt.Sprintf("worker-%d reached %d (gt=%d)", workerID, count, gt)
							ctrl.logs.Update(func(xs []string) []string {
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
		defer close(doneCh)
		wg.Wait()
		if ctrl.viewCtx.Err() != nil {
			return
		}
		gtFinal := groundTruth.Load()
		finalDone := make(chan struct{})
		ctrl.c.Post(func() {
			defer close(finalDone)
			if !ctrl.isCurrentRun(gen) {
				return
			}
			ctrl.atomicTotal.Set(gtFinal)
			uiFinal := ctrl.uiTotal.Peek()
			if uiFinal == gtFinal {
				ctrl.checksumMatch.Set(fmt.Sprintf("PASS (exact match: %d == %d)", uiFinal, gtFinal))
			} else {
				ctrl.checksumMatch.Set(fmt.Sprintf("MISMATCH (ui=%d, atomic=%d, diff=%d)", uiFinal, gtFinal, gtFinal-uiFinal))
			}
			ctrl.running.Set(false)
			ctrl.status.Set(fmt.Sprintf("Finished %s stress run. Click UI controls during run to test contention.", dur))
		})
		select {
		case <-finalDone:
		case <-ctrl.viewCtx.Done():
			return
		}
		postTimer := time.NewTimer(ctrl.cfg.postStopWait)
		defer postTimer.Stop()
		select {
		case <-postTimer.C:
		case <-ctrl.viewCtx.Done():
			return
		}
		if ctrl.viewCtx.Err() != nil {
			return
		}
		ctrl.c.Post(func() {
			if !ctrl.isCurrentRun(gen) {
				return
			}
			ctrl.gorAfter.Set(runtime.NumGoroutine())
		})
	}()

	return doneCh
}

// p5ThreadsView runs 8 concurrent goroutines pushing high-frequency updates
// every 1-2ms into MyGo Signals via Context.Post (required because MyGo's
// reactive graph is single-UI-goroutine).
func p5ThreadsView(c *ui.Context) {
	ctrl := newP5Controller(c, defaultP5Config())
	ui.OnCleanup(ctrl.dispose)

	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(theme.MainPanel).Children(func() {
			ui.Text("P5 — Concurrency & Thread Safety Stress Test").Style(theme.Title)
			ui.Text("MyGo v1.0.0-beta.16 reactive graph is single-UI-goroutine (internal/reactive/reactive.go:29); background workers MUST marshal updates via c.Post.").Style(theme.Muted)

			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.PrimaryButton("Start 15s Quick").Disabled(ctrl.running.Get).OnClick(func() { ctrl.startRun(15 * time.Second) })
				ui.Button("Start 60s Full").Disabled(ctrl.running.Get).OnClick(func() { ctrl.startRun(60 * time.Second) })
				ui.Button("Stop").Disabled(func() bool { return !ctrl.running.Get() }).OnClick(ctrl.stopRun)
			})

			ui.Column().Style(theme.Card).Children(func() {
				ui.Text(ctrl.status).Style(theme.Body)
				ui.Text(func() string { return fmt.Sprintf("UI Signal Counter:  %d", ctrl.uiTotal.Get()) }).Style(theme.Mono)
				ui.Text(func() string { return fmt.Sprintf("Atomic Ground Truth: %d", ctrl.atomicTotal.Get()) }).Style(theme.Mono)
				ui.Text(func() string { return fmt.Sprintf("Checksum Result:    %s", ctrl.checksumMatch.Get()) }).Style(theme.Mono)
				ui.Text(func() string {
					return fmt.Sprintf("Goroutines: baseline=%d  current=%d  post-stop=%d",
						ctrl.gorBaseline.Get(), runtime.NumGoroutine(), ctrl.gorAfter.Get())
				}).Style(theme.Mono)
			})

			ui.Column().Style(theme.Card).Children(func() {
				ui.Text("Recent Worker Milestones (last 12)").Style(theme.Subtitle)
				ui.For(ctrl.logs, func(line string) string { return line }, func(line string) {
					ui.Text(line).Style(theme.Mono)
				})
			})
		})
	})
}
