package desktop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/core/prefs"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type notice struct {
	taskID string
	ref    runner.ApprovalRef
	runID  uint64
	native *mygo.Notification
	cancel context.CancelFunc
}

func (d *desktop) dismiss(id string) {
	if n := d.notes[id]; n != nil {
		delete(d.notes, id)
		n.cancel()
		n.native.Close()
	}
}

func notificationBody(ev runner.GlobalEvent, p prefs.Preferences) string {
	if !p.NotificationsEnabled {
		return ""
	}
	switch {
	case ev.ApprovalID != "" && p.NotifyOnApproval:
		return "有一项操作等待审批"
	case ev.Outcome == runner.RunCompleted && p.NotifyOnComplete:
		return "一项任务已完成"
	case ev.Outcome == runner.RunFailed && p.NotifyOnError:
		return "一项任务失败，请打开 Sparrow 查看"
	}
	return ""
}

func (d *desktop) notify(ev runner.GlobalEvent) {
	if d.ending || !mygo.NotificationsSupported() {
		return
	}
	if ev.Outcome != "" {
		if d.latestRun == nil {
			d.latestRun = make(map[string]uint64)
		}
		if ev.RunID <= d.deletedAt[ev.SessionID] || ev.RunID <= d.latestRun[ev.SessionID] {
			return
		}
		d.latestRun[ev.SessionID] = ev.RunID
	}
	body := notificationBody(ev, d.opts.Prefs.Get().Preferences)
	if body == "" {
		return
	}
	if w := d.owner(ev.SessionID); w != nil && w.win.IsVisible() && w.win.IsFocused() && w.store.Chat.SessionID.Peek() == ev.SessionID && (w.store.ScheduleVisible == nil || !w.store.ScheduleVisible.Peek()) {
		return
	}
	ref := runner.ApprovalRef{SessionID: ev.SessionID, ApprovalID: ev.ApprovalID, Order: ev.ApprovalOrder}
	if ref.ApprovalID != "" {
		if !slices.Contains(d.requests(), ref) {
			return
		}
		if d.lastApproval == nil {
			d.lastApproval = make(map[runner.ApprovalRef]bool)
		}
		if d.lastApproval[ref] {
			return
		}
		d.lastApproval[ref] = true
	}
	d.showNotice(ev, ref, body, "")
}

func (d *desktop) notifyTask(id string) {
	if d.ending || !mygo.NotificationsSupported() {
		return
	}
	p := d.opts.Prefs.Get().Preferences
	if p.NotificationsEnabled && p.NotifyOnError {
		d.showNotice(runner.GlobalEvent{}, runner.ApprovalRef{}, "定时任务未能启动，请打开 Sparrow 查看", id)
	}
}

func (d *desktop) showNotice(ev runner.GlobalEvent, ref runner.ApprovalRef, body, task string) {
	if d.notes == nil {
		d.notes = make(map[string]*notice)
	}
	// Bound native objects in a long-lived tray process. Pending approvals
	// stay live until their individual decisions arrive.
	if ev.RunID != 0 {
		const maxResults = 100
		var oldest string
		count := 0
		for id, n := range d.notes {
			if n.runID == 0 {
				continue
			}
			count++
			if oldest == "" || n.runID < d.notes[oldest].runID {
				oldest = id
			}
		}
		if count >= maxResults {
			d.dismiss(oldest)
		}
	}
	if task != "" {
		for id, n := range d.notes {
			if n.taskID == task {
				d.dismiss(id)
			}
		}
	}
	id := rand.Text()
	native := mygo.NewNotification(mygo.NotificationOptions{ID: id, Title: "Sparrow", Body: body, Group: fmt.Sprintf("%x", sha256.Sum256([]byte(ev.SessionID)))})
	ctx, cancel := context.WithCancel(context.Background())
	n := &notice{taskID: task, ref: ref, runID: ev.RunID, native: native, cancel: cancel}
	d.notes[id] = n
	go func() {
		err := native.ShowContext(ctx)
		cancel()
		mygo.App.WhenReady(func() {
			if d.notes[id] != n {
				native.Close()
				return
			}
			if err == nil && d.notificationError != "" {
				d.notificationError = ""
				if e := d.editor; e != nil {
					e.post(func() { e.notificationHint.Set("") })
				}
			}
			if err != nil {
				d.dismiss(id)
				d.notificationError = "无法显示通知。请在「系统设置 → 通知 → Sparrow」中允许通知。"
				if e := d.editor; e != nil {
					e.post(func() { e.notificationHint.Set(d.notificationError) })
				}
			}
		})
	}()
}

func (d *desktop) notificationClick(id string) {
	n := d.notes[id]
	if n == nil {
		d.locate(runner.ApprovalRef{})
		return
	}
	d.dismiss(id)
	if n.taskID != "" {
		d.withWork(func(w *workspace) {
			if w.store.OpenSchedule != nil {
				w.store.OpenSchedule(n.taskID)
			} else {
				w.ctx.Toast("定时任务未能启动，请检查目录、模型和凭证")
			}
		})
		return
	}
	if n.runID != 0 {
		d.openResult(n.ref.SessionID, n.runID)
		return
	}
	d.locate(n.ref)
}

func (d *desktop) locate(ref runner.ApprovalRef) {
	d.withWork(func(w *workspace) {
		if ref.SessionID == "" || (ref.ApprovalID != "" && !slices.Contains(d.requests(), ref)) {
			w.ctx.Toast("此通知已过期或审批已处理。")
			return
		}
		if ref.ApprovalID != "" {
			w.store.Sidebar.OpenPendingApproval(ref.SessionID, ref.ApprovalID)
		} else {
			w.store.Sidebar.OpenSession(ref.SessionID)
		}
	})
}

func (d *desktop) openResult(id string, runID uint64) {
	d.withWork(func(w *workspace) {
		source, ok := d.opts.Runner.(interface{ SessionStored(string) (bool, error) })
		if !ok || runID <= d.deletedAt[id] {
			w.ctx.Toast("此通知已过期。")
			return
		}
		sidebar := w.store.Sidebar
		gen := sidebar.NextNavigation()
		go func() {
			exists, err := source.SessionStored(id)
			w.ctx.Post(func() {
				if w.win.IsDestroyed() || !sidebar.IsLatestNavigation(gen) {
					return
				}
				switch {
				case runID <= d.deletedAt[id] || (!exists && err == nil):
					w.ctx.Toast("此通知已过期，会话已删除。")
				case err != nil:
					w.ctx.Toast("暂时无法读取会话，请从侧栏重试。")
				default:
					sidebar.OpenSession(id)
				}
			})
		}()
	})
}
