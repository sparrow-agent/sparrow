package runner

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

const reminderRetry = 2 * time.Second

// Protected by managedSession.mu. Claimed prompts never enter the composer.
type reminderState struct {
	disabled   bool
	next       time.Time // SDK snapshot for status reads and quit/resume on the UI thread
	timer      *time.Timer
	generation uint64
	queue      []string
	claiming   bool
	warning    string
	starting   string
}

// SetReminderGuard installs the desktop's UI-thread idle check.
// The callback runs without runner locks and must respect cancellation.
func (m *SessionManager) SetReminderGuard(fn func(context.Context, string) bool) {
	m.mu.Lock()
	m.reminderGuard = fn
	m.mu.Unlock()
}

// PauseReminders serializes quit confirmation with final run admission.
func (m *SessionManager) PauseReminders() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.remindersPaused.Store(true)
	for _, ms := range m.sessions {
		ms.mu.Lock()
		ms.stopReminderLocked()
		ms.mu.Unlock()
	}
}

// ResumeReminders rechecks overdue reminders after a canceled quit.
func (m *SessionManager) ResumeReminders() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.remindersPaused.Swap(false) {
		return
	}
	for _, ms := range m.sessions {
		ms.mu.Lock()
		ms.scheduleReminderLocked(0)
		ms.mu.Unlock()
	}
}

func (ms *managedSession) hasRemindersLocked() bool {
	r := &ms.reminders
	return !r.disabled && (r.claiming || len(r.queue) > 0 || !r.next.IsZero())
}

func (ms *managedSession) stopReminderLocked() {
	r := &ms.reminders
	r.generation++
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

// Refresh from the SDK on worker threads. Its change events are invalidations.
func (ms *managedSession) armReminderLocked(minDelay time.Duration) {
	if !ms.closed && !ms.reminders.disabled {
		ms.reminders.next = ms.sess.NextReminderFire()
	}
	ms.scheduleReminderLocked(minDelay)
}

func (ms *managedSession) scheduleReminderLocked(minDelay time.Duration) {
	ms.stopReminderLocked()
	r := &ms.reminders
	if ms.closed || r.disabled || ms.runInFlight || ms.opInFlight || ms.state != StateIdle || ms.hasConflict || ms.mgr.remindersPaused.Load() || ms.mgr.baseCtx.Err() != nil {
		return
	}
	delay := minDelay
	if len(r.queue) == 0 {
		next := r.next
		if next.IsZero() {
			r.warning = ""
			return
		}
		delay = max(delay, next.Sub(ms.mgr.clock()))
	}
	gen := r.generation
	r.timer = time.AfterFunc(delay, func() { ms.wakeReminder(gen) })
}

func (ms *managedSession) wakeReminder(gen uint64) {
	m := ms.mgr
	m.mu.RLock()
	guard := m.reminderGuard
	m.mu.RUnlock()
	// Do not reserve a run while waiting for the UI. User input wins.
	allowed := guard == nil || guard(m.baseCtx, ms.id)
	leave, err := workspace.Admit()
	if err == nil {
		defer leave()
	}
	ms.mu.Lock()
	r := &ms.reminders
	if gen != r.generation || ms.closed || ms.runInFlight || ms.opInFlight || ms.hasConflict || ms.state != StateIdle || m.remindersPaused.Load() || m.baseCtx.Err() != nil {
		ms.mu.Unlock()
		return
	}
	if !allowed || err != nil {
		ms.armReminderLocked(reminderRetry)
		ms.mu.Unlock()
		return
	}
	ms.stopReminderLocked()
	ms.runInFlight = true
	sess, base, root, cwd, info := ms.sess, ms.stamp, ms.explicitRoot, ms.cwd, ms.cwdInfo
	claim := len(r.queue) == 0
	ms.mu.Unlock()

	retry := func(warning string) {
		ms.mu.Lock()
		ms.runInFlight = false
		ms.armReminderLocked(reminderRetry)
		dispatch := false
		if !ms.closed && warning != "" && warning != r.warning {
			r.warning = warning
			st := ms.statusLocked()
			dispatch = ms.enqueueLocked([]SessionEvent{{SessionID: ms.id, Kind: SessionEventStatus, Status: &st}}, []GlobalEvent{{SessionID: ms.id, Status: &st}})
		}
		ms.mu.Unlock()
		if dispatch {
			ms.flushEvents()
		}
	}
	const dirWarning = "提醒已暂停，请检查原工作目录是否仍然可用。"
	dir, err := workspace.Open(cwd)
	if err != nil {
		retry(dirWarning)
		return
	}
	defer dir.Close()
	unchanged, release, err := gitx.WatchDirectory(dir.Identity().Path)
	if err != nil {
		retry(dirWarning)
		return
	}
	defer release()
	if info == nil || !os.SameFile(dir.Identity().Info(), info) || dir.Validate() != nil || sess.WorkingDir() != cwd {
		retry(dirWarning)
		return
	}
	leaf := sess.LeafID()
	stamp, err := readStoreStamp(m.store, ms.id, leaf, root && leaf == "")
	if err != nil {
		retry("提醒已暂停，请检查会话记录是否可读。")
		return
	}
	if conflictsBeforeSend(base, stamp) {
		ms.markConflictAndClear(false, false)
		return
	}
	// Store and directory checks can be slow. Recheck the UI before consuming
	// a reminder, including when resuming an already claimed batch.
	if guard != nil && !guard(m.baseCtx, ms.id) {
		retry("")
		return
	}
	if claim {
		ms.mu.Lock()
		if ms.closed || m.remindersPaused.Load() || m.baseCtx.Err() != nil {
			ms.mu.Unlock()
			retry("")
			return
		}
		r.claiming = true
		ms.mu.Unlock()
		// SDK emits ReminderUpdateEvent synchronously. runInFlight excludes
		// manual sends and idle mutations across claim and stream admission.
		due := sess.ClaimDueReminders(m.clock())
		ms.mu.Lock()
		r.claiming = false
		if !ms.closed {
			r.queue = due
		}
		ms.mu.Unlock()
		if len(due) == 0 {
			retry("")
			return
		}
	}
	if m.baseCtx.Err() != nil || m.remindersPaused.Load() {
		retry("")
		return
	}
	beforeRefresh := sess
	if err := ms.refreshHandleIfStale(m.baseCtx); err != nil {
		retry("提醒已暂停，请检查模型和凭证配置。")
		return
	}
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return
	}
	prompt := r.queue[0]
	sess = ms.sess
	ms.mu.Unlock()
	if sess != beforeRefresh && guard != nil && !guard(m.baseCtx, ms.id) {
		retry("")
		return
	}
	if sess.WorkingDir() != cwd || dir.Validate() != nil {
		retry(dirWarning)
		return
	}
	// Only admission removes the head. Never expand model-supplied references.
	_ = m.startPrepared(ms, sess, preparedSend{reminder: true, consume: unchanged, request: SendRequest{Text: prompt}, parts: []agent.ContentPart{agent.TextPart(prompt)}, stamp: stamp})
}

// Delay the timeline row until the first SDK event. A busy rejection
// before any events must not leave a duplicate message or failure notice.
func (ms *managedSession) reminderRejected(err error) bool {
	ms.mu.Lock()
	r := &ms.reminders
	if r.starting == "" {
		ms.mu.Unlock()
		return false
	}
	prompt := r.starting
	r.starting = ""
	busy := errors.Is(err, agent.ErrSessionBusy) && !ms.aborted
	var dispatch bool
	if busy {
		r.queue = append([]string{prompt}, r.queue...)
		ms.state = StateIdle
		ms.runInFlight = false
		ms.runCancel = nil
		ms.runDone = nil
		ms.armReminderLocked(reminderRetry)
		st := ms.statusLocked()
		dispatch = ms.enqueueLocked([]SessionEvent{{SessionID: ms.id, Kind: SessionEventStatus, Status: &st}}, []GlobalEvent{{SessionID: ms.id, Status: &st}})
	} else {
		patch := ms.reducer.AppendUserMessage(prompt, nil, "")
		dispatch = ms.enqueueLocked([]SessionEvent{{SessionID: ms.id, Kind: SessionEventPatch, Patch: &patch}}, nil)
	}
	ms.mu.Unlock()
	if dispatch {
		ms.flushEvents()
	}
	return busy
}
