package desktop

import (
	"context"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// The controller belongs to the process. A failed initial load waits for a
// successful Retry, independent of the lifetime of any workspace window.
func (d *desktop) startSchedules() {
	s := d.opts.Schedules
	if s == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.OnStartFailure(func(id string) {
		mygo.App.WhenReady(func() { d.notifyTask(id) })
	})
	go func() {
		defer close(done)
		events, off := s.Subscribe()
		defer off()
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-events:
				if !ok || ctx.Err() != nil {
					return
				}
				if _, err := s.List(); err == nil {
					if err := s.Run(ctx); err == nil || ctx.Err() != nil {
						return
					}
				}
			}
		}
	}()
	d.stopSchedules = func() { cancel(); <-done; s.OnStartFailure(nil) }
}

func countScheduled(ids []string, statuses map[string]runner.SessionStatus) int {
	n := 0
	for _, id := range ids {
		switch statuses[id].State {
		case runner.StateRunning, runner.StateAwaitingApproval:
		default:
			n++
		}
	}
	return n
}
