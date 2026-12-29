package desktop

import (
	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// Subscribe before the initial read. Events invalidate the process snapshot;
// never apply potentially stale event payloads from different workers directly.
func (d *desktop) observeStatuses() func() {
	off := d.opts.Runner.SubscribeGlobal(func(ev runner.GlobalEvent) {
		if ev.Status != nil || ev.Deleted || ev.Outcome != "" || ev.ApprovalID != "" {
			mygo.App.WhenReady(func() {
				d.refreshStatuses()
				if ev.Deleted {
					// Keep the deletion watermark. A terminal event may still be
					// waiting in the old handle's dispatch queue.
					if d.deletedAt == nil {
						d.deletedAt = make(map[string]uint64)
					}
					d.deletedAt[ev.SessionID] = max(d.deletedAt[ev.SessionID], ev.RunID)
					if d.latestRun[ev.SessionID] <= ev.RunID {
						delete(d.latestRun, ev.SessionID)
					}
					for id, n := range d.notes {
						if n.ref.SessionID == ev.SessionID && n.runID <= ev.RunID {
							d.dismiss(id)
						}
					}
				}
				if ev.Outcome != "" || ev.ApprovalID != "" {
					d.notify(ev)
				}
			})
		}
	})
	d.refreshStatuses()
	return off
}

func (d *desktop) refreshStatuses() {
	if d.ending {
		return
	}
	d.statuses = d.opts.Runner.ActiveStatuses()
	d.pending = state.CountPending(d.statuses)
	d.updateBadge()
	for _, w := range d.windows {
		if w.ctx != nil {
			w.ctx.Post(func() { d.syncWorkStatuses(w) })
		}
	}
	if e := d.editor; e != nil {
		e.post(func() { e.pending.Set(d.pending) })
	}
}

func (d *desktop) syncWorkStatuses(w *workspace) {
	if w.win != nil && !w.win.IsDestroyed() {
		w.store.Sidebar.Statuses.Set(d.statuses)
	}
}
