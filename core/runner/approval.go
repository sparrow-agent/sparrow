package runner

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sparrow-agent/sparrow-agent/agent"
)

var approvalOrder atomic.Uint64

type pendingApproval struct {
	order    uint64
	ch       chan agent.ApprovalDecision
	cancelCh chan struct{}
	resolved bool
	canceled bool
}

// approvalBroker coordinates tool approval prompts between agent.Session
// worker goroutines and UI decision callbacks for a single managed session.
type approvalBroker struct {
	mu              sync.Mutex
	pending         map[string]*pendingApproval
	onPendingChange func(pendingCount int)
}

func newApprovalBroker(onPendingChange func(pendingCount int)) *approvalBroker {
	return &approvalBroker{
		pending:         make(map[string]*pendingApproval),
		onPendingChange: onPendingChange,
	}
}

func (b *approvalBroker) getOrCreateLocked(id string) *pendingApproval {
	if entry, ok := b.pending[id]; ok {
		return entry
	}
	entry := &pendingApproval{order: approvalOrder.Add(1),
		ch:       make(chan agent.ApprovalDecision, 1),
		cancelCh: make(chan struct{}),
	}
	b.pending[id] = entry
	return entry
}

// Prepare pre-registers an approval ID when ApprovalRequiredEvent is observed
// so an immediate ResolveApproval call racing with Handler entry still succeeds.
func (b *approvalBroker) Prepare(approvalID string) int {
	if approvalID == "" {
		return b.PendingCount()
	}
	b.mu.Lock()
	b.getOrCreateLocked(approvalID)
	count := b.pendingCountLocked()
	b.mu.Unlock()
	return count
}

// Handler blocks until Resolve supplies a decision, ctx is canceled, or
// CancelAll aborts pending approvals.
func (b *approvalBroker) Handler(ctx context.Context, req agent.ApprovalRequest) (agent.ApprovalDecision, error) {
	b.mu.Lock()
	entry := b.getOrCreateLocked(req.ID)
	alreadyCanceled := entry.canceled
	cancelCh := entry.cancelCh
	count := b.pendingCountLocked()
	b.mu.Unlock()

	if alreadyCanceled {
		b.removeAndNotify(req.ID)
		return agent.ApprovalDecision{Allow: false, Reason: "aborted"}, context.Canceled
	}

	if b.onPendingChange != nil {
		b.onPendingChange(count)
	}
	defer b.removeAndNotify(req.ID)

	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case dec := <-entry.ch:
		return dec, nil
	case <-cancelCh:
		return agent.ApprovalDecision{Allow: false, Reason: "aborted"}, context.Canceled
	case <-ctx.Done():
		return agent.ApprovalDecision{Allow: false, Reason: "aborted"}, ctx.Err()
	}
}

// Resolve delivers dec to the pending approval request idempotently.
// Duplicate calls or unknown/canceled IDs return ErrApprovalNotFound.
func (b *approvalBroker) Resolve(approvalID string, dec agent.ApprovalDecision) error {
	b.mu.Lock()
	entry, ok := b.pending[approvalID]
	if !ok || entry.resolved || entry.canceled {
		b.mu.Unlock()
		return ErrApprovalNotFound
	}
	entry.resolved = true
	entry.ch <- dec
	b.mu.Unlock()
	return nil
}

// CancelAll cancels every currently pending approval request.
func (b *approvalBroker) CancelAll() {
	b.mu.Lock()
	for id, entry := range b.pending {
		if !entry.canceled {
			entry.canceled = true
			close(entry.cancelCh)
		}
		delete(b.pending, id)
	}
	b.mu.Unlock()
}

// PendingCount reports the number of unresolved, uncanceled approval requests.
func (b *approvalBroker) PendingCount() int {
	b.mu.Lock()
	count := b.pendingCountLocked()
	b.mu.Unlock()
	return count
}

func (b *approvalBroker) pendingCountLocked() int {
	count := 0
	for _, entry := range b.pending {
		if !entry.resolved && !entry.canceled {
			count++
		}
	}
	return count
}

func (b *approvalBroker) removeAndNotify(approvalID string) {
	b.mu.Lock()
	delete(b.pending, approvalID)
	count := b.pendingCountLocked()
	b.mu.Unlock()
	if b.onPendingChange != nil {
		b.onPendingChange(count)
	}
}

// ApprovalRef contains only the routing identity, never tool arguments.
type ApprovalRef struct {
	SessionID, ApprovalID string
	Order                 uint64
}

func (b *approvalBroker) orderOf(id string) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p := b.pending[id]; p != nil && !p.canceled && !p.resolved {
		return p.order
	}
	return 0
}

func (m *SessionManager) PendingRequests() []ApprovalRef {
	var refs []ApprovalRef
	m.mu.RLock()
	for id, ms := range m.sessions {
		b := ms.broker
		b.mu.Lock()
		for aid, p := range b.pending {
			if !p.canceled && !p.resolved {
				refs = append(refs, ApprovalRef{id, aid, p.order})
			}
		}
		b.mu.Unlock()
	}
	m.mu.RUnlock()
	slices.SortFunc(refs, func(a, b ApprovalRef) int { return cmp.Compare(a.Order, b.Order) })
	return refs
}
