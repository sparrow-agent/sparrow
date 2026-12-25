package main

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestP5ConcurrentPostChecksum verifies that high-frequency concurrent updates
// marshaled through Context.Post match the atomic ground truth with zero data
// races under `go test -race`.
func TestP5ConcurrentPostChecksum(t *testing.T) {
	var (
		ctx   *ui.Context
		total *ui.Signal[int64]
		label *ui.Signal[string]
	)
	tt := ui.NewTester(func() {
		ctx = ui.Current()
		total = ui.NewSignal(int64(0))
		label = ui.NewSignal("init")
		ui.Textf("%d:%s", total, label)
	}, 400, 120)
	defer tt.Close()

	const workers = 8
	const perWorker = 500
	var groundTruth atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perWorker {
				groundTruth.Add(1)
				ctx.Post(func() {
					total.Update(func(v int64) int64 { return v + 1 })
					if i%100 == 0 {
						label.Set("tick")
					}
				})
				if i%50 == 0 {
					runtime.Gosched()
				}
			}
		}()
	}

	wg.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if total.Peek() == groundTruth.Load() {
			break
		}
		time.Sleep(time.Millisecond)
	}

	want := int64(workers * perWorker)
	if got := total.Peek(); got != want {
		t.Fatalf("signal counter mismatch: got %d, want %d (atomic=%d)", got, want, groundTruth.Load())
	}
}

// TestP5ControllerRealWorkersRaceAndChecksum exercises the real p5Controller
// worker goroutines (including milestone log formatting) under `-race`.
func TestP5ControllerRealWorkersRaceAndChecksum(t *testing.T) {
	var ctrl *p5Controller
	tt := ui.NewTester(func() {
		ctrl = newP5Controller(ui.Current(), p5Config{
			workers:      8,
			logEvery:     10,
			baseInterval: time.Millisecond,
			postStopWait: 20 * time.Millisecond,
		})
		ui.OnCleanup(ctrl.dispose)
		ui.Text(ctrl.checksumMatch)
	}, 400, 120)
	defer tt.Close()

	done := ctrl.startRun(120 * time.Millisecond)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		select {
		case <-done:
			goto finished
		default:
			time.Sleep(2 * time.Millisecond)
		}
	}
	t.Fatal("timed out waiting for p5Controller run to finish")

finished:
	tt.Frame()
	if ctrl.running.Peek() {
		t.Fatalf("expected running=false after completion")
	}
	uiVal := ctrl.uiTotal.Peek()
	gtVal := ctrl.atomicTotal.Peek()
	if gtVal <= 0 || uiVal != gtVal {
		t.Fatalf("counter mismatch: ui=%d atomic=%d", uiVal, gtVal)
	}
	if got := ctrl.checksumMatch.Peek(); !strings.Contains(got, "PASS") {
		t.Fatalf("expected PASS checksum, got %q", got)
	}
	if len(ctrl.logs.Peek()) == 0 {
		t.Fatalf("expected milestone logs to be populated")
	}
}

// TestP5ControllerDisposeWhileRunningDoesNotBlock verifies that closing the
// window (stopping UI queue pumping) unblocks the coordinator goroutine cleanly.
func TestP5ControllerDisposeWhileRunningDoesNotBlock(t *testing.T) {
	var ctrl *p5Controller
	tt := ui.NewTester(func() {
		ctrl = newP5Controller(ui.Current(), p5Config{
			workers:      8,
			logEvery:     5,
			baseInterval: time.Millisecond,
			postStopWait: 500 * time.Millisecond,
		})
		ui.OnCleanup(ctrl.dispose)
		ui.Text(ctrl.status)
	}, 400, 120)

	done := ctrl.startRun(10 * time.Second)
	time.Sleep(30 * time.Millisecond)

	// Simulate window close while workers are actively posting; no further tt.Frame() calls.
	tt.Close()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("p5Controller coordinator goroutine blocked after view disposal")
	}
}

// TestP5ControllerRestartDropsStaleCallbacks confirms that queued callbacks from
// an older run generation do not mutate the state of a newer run.
func TestP5ControllerRestartDropsStaleCallbacks(t *testing.T) {
	var ctrl *p5Controller
	tt := ui.NewTester(func() {
		ctrl = newP5Controller(ui.Current(), p5Config{
			workers:      4,
			logEvery:     5,
			baseInterval: time.Millisecond,
			postStopWait: 10 * time.Millisecond,
		})
		ui.OnCleanup(ctrl.dispose)
		ui.Text(ctrl.checksumMatch)
	}, 400, 120)
	defer tt.Close()

	// Run #1 without pumping frames so callbacks queue up.
	done1 := ctrl.startRun(5 * time.Second)
	time.Sleep(25 * time.Millisecond)
	ctrl.stopRun()

	// Immediately start run #2 (bumps runGen).
	done2 := ctrl.startRun(60 * time.Millisecond)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		select {
		case <-done1:
			select {
			case <-done2:
				goto bothDone
			default:
			}
		default:
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("timed out waiting for restarted p5Controller runs")

bothDone:
	tt.Frame()
	if uiVal, gtVal := ctrl.uiTotal.Peek(), ctrl.atomicTotal.Peek(); gtVal <= 0 || uiVal != gtVal {
		t.Fatalf("stale callbacks corrupted restarted run: ui=%d atomic=%d", uiVal, gtVal)
	}
	if got := ctrl.checksumMatch.Peek(); !strings.Contains(got, "PASS") {
		t.Fatalf("expected PASS after restart, got %q", got)
	}
}

func TestP5TabSwitchCancelsRunAndRemounts(t *testing.T) {
	tab := ui.NewSignal(0)
	var ctrl *p5Controller
	tt := ui.NewTester(func() {
		ui.TabPanels(tab, func() {
			ctrl = newP5Controller(ui.Current(), defaultP5Config())
			ui.OnCleanup(ctrl.dispose)
			ui.Text(ctrl.status)
		}, func() { ui.Text("Other tab") })
	}, 500, 120)
	defer tt.Close()

	old := ctrl
	done := old.startRun(time.Minute)
	tab.Set(1)
	tt.Frame()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("switching away did not stop P5")
	}

	tab.Set(0)
	tt.Frame()
	if ctrl == old || ctrl.running.Peek() || ctrl.uiTotal.Peek() != 0 {
		t.Fatal("P5 did not remount with fresh state")
	}
}
