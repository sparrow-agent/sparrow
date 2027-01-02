package runner

import (
	"time"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

func (m *SessionManager) reaperLoop() {
	defer m.reaperWG.Done()
	ticker := time.NewTicker(m.reapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.reapOnce()
		}
	}
}

// reapOnce evicts idle, unpinned sessions whose inactivity has reached IdleTTL.
// Subscribers registered via Subscribe are preserved so re-opening restores UI updates.
func (m *SessionManager) reapOnce() int {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return 0
	}
	defer leave()
	if m.idleTTL <= 0 {
		return 0
	}
	now := m.clock()

	var toClose []*managedSession
	m.mu.Lock()
	for id, ms := range m.sessions {
		if m.isPinnedLocked(id) {
			continue
		}
		ms.mu.Lock()
		eligible := !ms.closed &&
			ms.state == StateIdle &&
			!ms.runInFlight &&
			!ms.opInFlight &&
			!ms.hasRemindersLocked() &&
			(ms.reminders.disabled || ms.sess.NextReminderFire().IsZero()) &&
			ms.broker.PendingCount() == 0 &&
			now.Sub(ms.lastActiveAt) >= m.idleTTL
		if eligible {
			ms.closed = true
			ms.stopReminderLocked()
			delete(m.sessions, id)
			toClose = append(toClose, ms)
		}
		ms.mu.Unlock()
	}
	m.mu.Unlock()

	for _, ms := range toClose {
		ms.closeHandle()
	}
	return len(toClose)
}

func (m *SessionManager) isPinnedLocked(id string) bool {
	for _, sid := range m.pinnedByOwner {
		if sid == id {
			return true
		}
	}
	return false
}
