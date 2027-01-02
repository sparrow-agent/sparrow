package desktop

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/schedule"
)

func (d *desktop) confirm(parent *mygo.Window, title, detail, action string) bool {
	if d.confirming || d.draining {
		return false
	}
	d.confirming = true
	defer func() { d.confirming = false }()
	result, err := mygo.Dialog.Message(mygo.MessageOptions{Parent: parent, Message: title, Detail: detail, Buttons: []string{"取消", action}, DefaultButton: 0, CancelButton: 0, DestructiveButtons: []int{1}})
	return err == nil && result.Button == 1
}

func savingTask(w *workspace) bool {
	if w.store == nil || w.store.ScheduleSaving == nil || !w.store.ScheduleSaving() {
		return false
	}
	focus(w.win)
	w.ctx.Toast("定时任务正在保存，请等待保存结果后重试。")
	return true
}

func (d *desktop) closeWork(w *workspace, ev *mygo.CloseEvent) {
	if ev.Quitting || w.closing {
		return
	}
	if d.confirming || d.draining {
		ev.PreventDefault()
		return
	}
	if savingTask(w) {
		ev.PreventDefault()
		return
	}
	if len(d.windows) == 1 {
		ev.PreventDefault()
		if d.opts.Prefs.Get().CloseToTray {
			w.win.Hide()
		} else {
			mygo.App.Quit()
		}
		return
	}
	tabs := activeTabs([]*workspace{w}, "")
	if len(tabs) == 0 && (w.store == nil || !hasDraft(w.store)) {
		return
	}
	if !d.confirm(w.win, "关闭这个窗口？", "此窗口所有会话的未发送文字、附件和未保存的定时任务表单将丢失。运行中的 Agent 任务会继续。"+tabDetail(tabs), "丢弃并关闭") {
		ev.PreventDefault()
		return
	}
	if len(tabs) > 0 {
		ev.PreventDefault()
		d.drain([]*workspace{w}, tabs, false, func() { w.closing = true; w.win.Close(); w.closing = false })
	}
}

// Keep consent for the single continuation after asynchronous cleanup.
// Completed runs may disappear. A new affected window, session or approval
// needs a fresh decision even when the totals happen to match.
type quitConsent struct {
	drafts    map[*workspace]bool
	sessions  map[string]runner.SessionStatus
	approvals map[runner.ApprovalRef]bool
	installed bool
}

func (q *quitConsent) covers(next quitConsent) bool {
	if q == nil || q.installed != next.installed {
		return false
	}
	for w := range next.drafts {
		if !q.drafts[w] {
			return false
		}
	}
	for ref := range next.approvals {
		if !q.approvals[ref] {
			return false
		}
	}
	for id, st := range next.sessions {
		if st.HasReminders && !q.sessions[id].HasReminders {
			return false
		}
		if st.PendingApprovals == 0 && st.State != runner.StateRunning && st.State != runner.StateCompacting && st.State != runner.StateAwaitingApproval {
			continue
		}
		old, ok := q.sessions[id]
		if !ok || old.OperationID != st.OperationID || old.State != st.State || old.PendingApprovals < st.PendingApprovals {
			return false
		}
	}
	return true
}

func (d *desktop) beforeQuit(ev *mygo.QuitEvent) {
	if ev.SessionEnding {
		for _, tab := range activeTabs(d.windows, "") {
			tab.Stop()
		}
		if cancel, ok := d.opts.Runner.(interface{ CancelAll() }); ok {
			cancel.CancelAll()
		}
		return
	}
	if d.confirming || d.draining {
		ev.PreventDefault()
		return
	}
	if r, ok := d.opts.Runner.(reminderController); ok {
		r.PauseReminders()
		defer func() {
			if !d.ending && !d.draining {
				r.ResumeReminders()
			}
		}()
	}
	resume := d.resumeQuit
	d.resumeQuit = nil
	for _, w := range d.windows {
		if savingTask(w) {
			ev.PreventDefault()
			return
		}
	}
	if jobs := d.opts.Schedules; jobs != nil {
		defer func() {
			if !d.ending && !d.draining {
				jobs.Resume()
			}
		}()
	}
	if e := d.editor; e != nil && e.st != nil && (e.st.DefaultsDirty.Peek() || e.nav.Busy()) {
		ev.PreventDefault()
		focus(e.win)
		e.post(func() {
			e.nav.Leave(func() { e.ctx.Toast("设置已处理，请再次选择退出或在更新窗口重新启动。") })
		})
		return
	}
	var scheduled []string
	if jobs := d.opts.Schedules; jobs != nil {
		var err error
		scheduled, err = jobs.Pause()
		if err != nil {
			ev.PreventDefault()
			if err == schedule.ErrStorage {
				go func() {
					msg := "定时任务记录已补写，请再次退出。"
					if jobs.Retry() != nil {
						msg = "无法保存定时任务记录。请修复存储后再次退出。"
					}
					mygo.RunOnMain(func() { d.withWork(func(w *workspace) { w.ctx.Toast(msg) }) })
				}()
			} else {
				d.withWork(func(w *workspace) { w.ctx.Toast("定时任务正在保存，请稍后重试退出。") })
			}
			return
		}
	}
	var running, approvals, compacting, reminders int
	consent := quitConsent{drafts: make(map[*workspace]bool)}
	for _, w := range d.windows {
		if w.store != nil && hasDraft(w.store) {
			consent.drafts[w] = true
		}
	}
	drafts := len(consent.drafts)
	statuses := d.opts.Runner.ActiveStatuses()
	consent.sessions = statuses
	consent.approvals = make(map[runner.ApprovalRef]bool)
	for _, ref := range d.requests() {
		consent.approvals[ref] = true
	}
	running = countScheduled(scheduled, statuses)
	for _, st := range statuses {
		if st.HasReminders {
			reminders++
		}
		approvals += st.PendingApprovals
		switch st.State {
		case runner.StateRunning, runner.StateAwaitingApproval:
			running++
		case runner.StateCompacting:
			compacting++
		}
	}
	tabs := activeTabs(d.windows, "")
	if reminders+drafts+running+approvals+compacting+len(tabs) > 0 {
		detail := fmt.Sprintf("将中断 %d 个运行任务、%d 个压缩任务，取消 %d 项待审批，并丢弃 %d 个窗口中的未发送文字、附件和未保存的定时任务表单。", running, compacting, approvals, drafts)
		if reminders > 0 {
			detail += fmt.Sprintf(" 退出或重新启动将清除 %d 个会话中尚未触发的提醒。", reminders)
		}
		installed := d.opts.Updater != nil && d.opts.Updater.Installed()
		consent.installed = installed
		if installed {
			detail += " 更新已安装，取消后仍会在下次启动生效。可通过“检查更新…”再次重新启动。"
		}
		if len(tabs) > 0 || len(scheduled) > 0 {
			ev.PreventDefault()
			// QuitEvent does not distinguish Quit from Relaunch. When an update
			// is installed, let the user explicitly choose the continuation.
			buttons := []string{"取消", "中断并退出"}
			if installed {
				buttons = append(buttons, "中断并重新启动")
			}
			destructive := []int{1}
			if installed {
				destructive = append(destructive, 2)
			}
			d.confirming = true
			r, err := mygo.Dialog.Message(mygo.MessageOptions{Message: "退出 Sparrow？", Detail: detail + tabDetail(tabs), Buttons: buttons, DefaultButton: 0, CancelButton: 0, DestructiveButtons: destructive})
			d.confirming = false
			if err != nil || r.Button < 1 {
				return
			}
			d.drain(d.windows, tabs, true, func() {
				d.resumeQuit = &consent
				if r.Button == 2 {
					mygo.App.Relaunch()
				} else {
					mygo.App.Quit()
				}
			})
			return
		}
		if !resume.covers(consent) && !d.confirm(nil, "退出 Sparrow？", detail, "中断并退出") {
			ev.PreventDefault()
			return
		}
	}
	d.ending = true
}

func activeTabs(windows []*workspace, id string) []state.ActiveTerminal {
	var tabs []state.ActiveTerminal
	for _, w := range windows {
		if w.store == nil || w.store.ActiveTerminals == nil {
			continue
		}
		for _, t := range w.store.ActiveTerminals(id) {
			t.Name = fmt.Sprintf("窗口 %d · %s", w.slot+1, t.Name)
			tabs = append(tabs, t)
		}
	}
	return tabs
}

func tabDetail(tabs []state.ActiveTerminal) string {
	if len(tabs) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n将结束 %d 个终端及其前后台任务。", len(tabs))
	for _, t := range tabs {
		b.WriteString("\n" + t.Name)
	}
	return b.String()
}

// Start every close before waiting. A timeout leaves the windows intact
// and the individual workers retain their directory reservations.
func waitTabs(tabs []state.ActiveTerminal, complete func(bool)) {
	var done []<-chan struct{}
	for _, tab := range tabs {
		done = append(done, tab.Stop())
	}
	go func() {
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for _, ch := range done {
			select {
			case <-ch:
			case <-timer.C:
				mygo.RunOnMain(func() { complete(false) })
				return
			}
		}
		mygo.RunOnMain(func() { complete(true) })
	}()
}

func (d *desktop) drain(windows []*workspace, tabs []state.ActiveTerminal, quit bool, resume func()) {
	d.draining = true
	for _, w := range windows {
		if w.store != nil {
			w.store.Draining.Set(true)
		}
	}
	waitTabs(tabs, func(ok bool) {
		if quit && ok && d.opts.Schedules != nil {
			for _, w := range windows {
				if w.store != nil && !w.store.Draining.Peek() {
					d.finishDrain(windows, quit, resume, nil)
					return
				}
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				err := d.opts.Schedules.Drain(ctx)
				mygo.RunOnMain(func() { d.finishDrain(windows, quit, resume, err) })
			}()
			return
		}
		var err error
		if !ok {
			err = context.DeadlineExceeded
		}
		d.finishDrain(windows, quit, resume, err)
	})
}

func (d *desktop) finishDrain(windows []*workspace, quit bool, resume func(), err error) {
	d.draining = false
	proceed := err == nil
	for _, w := range windows {
		if w.store == nil || w.win.IsDestroyed() {
			proceed = false
			continue
		}
		if !w.store.Draining.Peek() {
			proceed = false
		}
		w.store.Draining.Set(false)
		if err != nil && !quit {
			w.ctx.Toast("终端清理或任务保存尚未完成，请检查后重试")
		}
	}
	if quit && err != nil {
		d.confirming = true
		_, _ = mygo.Dialog.Message(quitFailure(err))
		d.confirming = false
	}
	if proceed {
		resume()
	} else if quit {
		if r, ok := d.opts.Runner.(reminderController); ok {
			r.ResumeReminders()
		}
		if d.opts.Schedules != nil {
			d.opts.Schedules.Resume()
		}
	}
}

func quitFailure(err error) mygo.MessageOptions {
	detail := "终端或定时任务尚未结束，请稍后重新退出。"
	if err == schedule.ErrStorage {
		detail = "执行记录未保存，请检查存储空间和权限后重新退出。"
	}
	return mygo.MessageOptions{Message: "Sparrow 未能退出", Detail: detail + "应用将继续运行，已中止的任务不会恢复。", Buttons: []string{"知道了"}, DefaultButton: 0, CancelButton: 0}
}
func hasDraft(a *state.AppStore) bool {
	return a.Composer.HasUnsent() || a.ScheduleEditing != nil && a.ScheduleEditing()
}

type reminderController interface {
	SetReminderGuard(func(context.Context, string, func()) bool)
	PauseReminders()
	ResumeReminders()
}

// The UI check and the short StateRunning transition share one main-thread
// callback. Cancellation cannot race a late callback into admitting a run.
func (d *desktop) allowReminder(ctx context.Context, id string, admit func()) bool {
	var once sync.Once
	var ok bool
	done := make(chan struct{})
	mygo.App.WhenReady(func() {
		once.Do(func() {
			ok = ctx.Err() == nil && d.reminderIdle(id)
			if ok && admit != nil {
				admit()
			}
			close(done)
		})
	})
	select {
	case <-done:
	case <-ctx.Done():
		once.Do(func() {})
	}
	return ok
}

func (d *desktop) reminderIdle(id string) bool {
	if d.ending || d.confirming || d.draining {
		return false
	}
	w := d.owner(id)
	if w == nil {
		return true
	}
	a := w.store
	return !w.closing && a.Chat.SessionID.Peek() == id && a.Chat.EditingBranch.Peek() == nil &&
		(w.ctx == nil || !w.ctx.FocusInOverlay()) && !a.Composer.BlocksReminder()
}
