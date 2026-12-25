package main

import (
	"runtime"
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
	for w := range workers {
		wg.Add(1)
		go func(id int) {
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
			_ = id
		}(w)
	}

	wg.Wait()
	// Drain queued Context.Post closures by advancing tester frames.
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
