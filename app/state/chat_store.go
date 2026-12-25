// Package state provides UI-thread reactive state bridges between core/runner
// and MyGo views.
package state

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// DefaultCoalesceInterval is the frame-level coalescing window for high-frequency
// streaming deltas and running tool output updates.
const DefaultCoalesceInterval = 16 * time.Millisecond

// ChatRunner is the minimal runner interface consumed by ChatState.
type ChatRunner interface {
	OpenSession(ctx context.Context, sessionID string, opts runner.OpenOptions) (*runner.SessionSnapshot, error)
	Snapshot(sessionID string) (*runner.SessionSnapshot, error)
	ReloadSession(ctx context.Context, sessionID string) (*runner.SessionSnapshot, error)
	ResolveApproval(sessionID, approvalID string, dec agent.ApprovalDecision) error
	Subscribe(sessionID string, fn func(runner.SessionEvent)) func()
	SetPinnedSession(sessionID string)
}

var _ ChatRunner = (*runner.SessionManager)(nil)

// DecodedImage holds an asynchronously decoded user message attachment.
type DecodedImage struct {
	ID       string
	MIMEType string
	Data     string
	Source   ui.ImageSource
	Decoded  bool
	Failed   bool
}

// ApprovalRowState holds reactive fields for an inline approval card.
type ApprovalRowState struct {
	ApprovalID string
	ToolCallID string
	ToolName   string
	Summary    string
	Arguments  string
	WorkingDir string
	Status     timeline.ApprovalStatus
	Scope      agent.ApprovalScope
	Reason     string
	Submitting bool
}

// ToolRowState holds reactive fields for a tool call card.
type ToolRowState struct {
	ToolCallID       string
	ToolName         string
	Summary          string
	Arguments        string
	Output           string
	SubagentActivity string
	SubagentTokens   int
	Status           timeline.ToolStatus
	IsError          bool
	StartedAt        time.Time
	EndedAt          time.Time
}

// TimelineRow is a ui.List row object with immutable identity (ID, Kind) and
// fine-grained per-field Signals so streaming updates never rebuild the list.
type TimelineRow struct {
	ID   string
	Kind timeline.ItemKind

	Text     *ui.Signal[string]
	Done     *ui.Signal[bool]
	Expanded *ui.Signal[bool]
	ShowFull *ui.Signal[bool]

	Meta     *ui.Signal[string]
	Notice   *ui.Signal[timeline.NoticeItem]
	Tool     *ui.Signal[ToolRowState]
	Approval *ui.Signal[ApprovalRowState]
	Images   *ui.Signal[[]*DecodedImage]
}

// ChatStateOptions configures ChatState behavior and callbacks.
type ChatStateOptions struct {
	CoalesceInterval time.Duration
	OnMissingCwd     func(sessionID string, err *session.MissingCwdError)
	OnSessionSynced  func(snap *runner.SessionSnapshot)
}

type pendingItemOp struct {
	op   timeline.PatchOp
	item timeline.Item
}

type flushedBatch struct {
	deleted     bool
	resetSnap   *runner.SessionSnapshot
	resetPatch  *timeline.Patch
	order       []string
	items       map[string]pendingItemOp
	hasUsage    bool
	usage       timeline.UsageSnapshot
	hasQueue    bool
	queue       timeline.QueueState
	hasStatus   bool
	status      runner.SessionStatus
	hasConflict bool
	conflict    string
}

// ChatState bridges a single active runner session to MyGo reactive Signals
// using c.Post and 16ms frame-level coalescing for high-frequency deltas.
type ChatState struct {
	SessionID   *ui.Signal[string]
	Title       *ui.Signal[string]
	Cwd         *ui.Signal[string]
	Model       *ui.Signal[string]
	Provider    *ui.Signal[string]
	Thinking    *ui.Signal[string]
	Status      *ui.Signal[runner.SessionStatus]
	Usage       *ui.Signal[timeline.UsageSnapshot]
	Queue       *ui.Signal[timeline.QueueState]
	ConflictMsg *ui.Signal[string]
	Items       *ui.Signal[[]*TimelineRow]

	runner ChatRunner
	opts   ChatStateOptions

	baseCtx    context.Context
	baseCancel context.CancelFunc

	// UI-thread only state.
	rowIndex      map[string]*TimelineRow
	expandedCache map[string]bool

	disposed atomic.Bool

	bufMu             sync.Mutex
	ctx               *ui.Context
	sessionGen        uint64
	reloadedCount     uint64
	unsub             func()
	coalesceInterval  time.Duration
	flushScheduled    bool
	flushTimer        *time.Timer
	pendingReset      *runner.SessionSnapshot
	pendingResetPatch *timeline.Patch
	pendingOrder      []string
	pendingItems      map[string]pendingItemOp
	hasUsage          bool
	latestUsage       timeline.UsageSnapshot
	hasQueue          bool
	latestQueue       timeline.QueueState
	hasStatus         bool
	latestStatus      runner.SessionStatus
	hasConflict       bool
	latestConflict    string
	pendingDeleted    bool
}

// NewChatState creates a ChatState bound to r. Call Bind(ui.Current()) when
// mounted inside a MyGo view.
func NewChatState(r ChatRunner, opts ChatStateOptions) *ChatState {
	interval := opts.CoalesceInterval
	if interval <= 0 {
		interval = DefaultCoalesceInterval
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &ChatState{
		SessionID:        ui.NewSignal(""),
		Title:            ui.NewSignal(""),
		Cwd:              ui.NewSignal(""),
		Model:            ui.NewSignal(""),
		Provider:         ui.NewSignal(""),
		Thinking:         ui.NewSignal(""),
		Status:           ui.NewSignal(runner.SessionStatus{State: runner.StateIdle}),
		Usage:            ui.NewSignal(timeline.UsageSnapshot{}),
		Queue:            ui.NewSignal(timeline.QueueState{}),
		ConflictMsg:      ui.NewSignal(""),
		Items:            ui.NewSignalFunc([]*TimelineRow(nil), nil),
		runner:           r,
		opts:             opts,
		baseCtx:          baseCtx,
		baseCancel:       baseCancel,
		rowIndex:         make(map[string]*TimelineRow),
		expandedCache:    make(map[string]bool),
		coalesceInterval: interval,
		pendingItems:     make(map[string]pendingItemOp),
	}
}

// Bind records the mounting UI context so background events can marshal updates
// through c.Post. Safe to call more than once.
func (s *ChatState) Bind(c *ui.Context) {
	if c == nil {
		return
	}
	s.bufMu.Lock()
	s.ctx = c
	gen := s.sessionGen
	hasPending := s.hasPendingLocked()
	if hasPending && !s.flushScheduled && !s.disposed.Load() {
		s.flushScheduled = true
		s.bufMu.Unlock()
		c.Post(func() { s.flush(gen) })
		return
	}
	s.bufMu.Unlock()
}

// Dispose cancels pending operations, unsubscribes from the runner, and drops
// any late c.Post callbacks. Idempotent.
func (s *ChatState) Dispose() {
	if !s.disposed.CompareAndSwap(false, true) {
		return
	}
	s.baseCancel()

	s.bufMu.Lock()
	s.sessionGen++
	unsub := s.unsub
	s.unsub = nil
	s.stopTimerLocked()
	s.clearPendingLocked()
	s.bufMu.Unlock()

	if unsub != nil {
		unsub()
	}
}

// OpenAndBind switches to sessionID asynchronously, subscribing before
// delivering the initial snapshot so concurrent live events are never lost.
func (s *ChatState) OpenAndBind(sessionID string, opts runner.OpenOptions) {
	if s.disposed.Load() || s.runner == nil {
		return
	}

	s.bufMu.Lock()
	s.sessionGen++
	gen := s.sessionGen
	oldUnsub := s.unsub
	s.unsub = nil
	s.stopTimerLocked()
	s.clearPendingLocked()
	s.bufMu.Unlock()

	if oldUnsub != nil {
		oldUnsub()
	}
	s.ConflictMsg.Set("")

	go func() {
		snap, err := s.runner.OpenSession(s.baseCtx, sessionID, opts)
		if err != nil {
			if s.disposed.Load() {
				return
			}
			var missingErr *session.MissingCwdError
			if errors.As(err, &missingErr) {
				s.postUI(gen, func() {
					if s.opts.OnMissingCwd != nil {
						s.opts.OnMissingCwd(sessionID, missingErr)
					}
				})
				return
			}
			errText := err.Error()
			s.postUI(gen, func() {
				if c := s.uiContext(); c != nil {
					c.Toast("打开会话失败：" + errText)
				}
			})
			return
		}

		if s.isStale(gen) {
			return
		}
		s.runner.SetPinnedSession(sessionID)

		unsub := s.runner.Subscribe(sessionID, func(ev runner.SessionEvent) {
			s.enqueueEvent(gen, ev)
		})

		s.bufMu.Lock()
		if s.disposed.Load() || s.sessionGen != gen {
			s.bufMu.Unlock()
			unsub()
			return
		}
		s.unsub = unsub
		s.bufMu.Unlock()

		// Refresh snapshot after subscribe so events emitted before Subscribe
		// are included in the reset baseline.
		if fresh, err := s.runner.Snapshot(sessionID); err == nil && fresh != nil {
			snap = fresh
		}
		s.enqueueInitialSnapshot(gen, snap)
	}()
}

// BindExisting attaches to an already-open session snapshot (e.g. after
// CreateSession or in tests), subscribing to subsequent live events.
func (s *ChatState) BindExisting(snap *runner.SessionSnapshot) {
	if s.disposed.Load() || snap == nil {
		return
	}

	s.bufMu.Lock()
	s.sessionGen++
	gen := s.sessionGen
	oldUnsub := s.unsub
	s.unsub = nil
	s.stopTimerLocked()
	s.clearPendingLocked()
	s.bufMu.Unlock()

	if oldUnsub != nil {
		oldUnsub()
	}

	if s.runner != nil {
		s.runner.SetPinnedSession(snap.SessionID)
		unsub := s.runner.Subscribe(snap.SessionID, func(ev runner.SessionEvent) {
			s.enqueueEvent(gen, ev)
		})
		s.bufMu.Lock()
		if s.disposed.Load() || s.sessionGen != gen {
			s.bufMu.Unlock()
			unsub()
			return
		}
		s.unsub = unsub
		s.bufMu.Unlock()
	}

	s.applySnapshotUI(gen, snap)
}

// ApplySnapshot writes a full session snapshot directly on the UI thread.
func (s *ChatState) ApplySnapshot(snap *runner.SessionSnapshot) {
	if s.disposed.Load() || snap == nil {
		return
	}
	s.bufMu.Lock()
	gen := s.sessionGen
	s.bufMu.Unlock()
	s.applySnapshotUI(gen, snap)
}

// ReloadCurrent reloads the active session from disk in a background goroutine.
func (s *ChatState) ReloadCurrent() {
	if s.disposed.Load() || s.runner == nil {
		return
	}
	sid := s.SessionID.Peek()
	if sid == "" {
		return
	}
	s.bufMu.Lock()
	gen := s.sessionGen
	beforeReload := s.reloadedCount
	s.bufMu.Unlock()

	go func() {
		snap, err := s.runner.ReloadSession(s.baseCtx, sid)
		if err != nil {
			if s.disposed.Load() {
				return
			}
			errText := err.Error()
			s.postUI(gen, func() {
				if c := s.uiContext(); c != nil {
					c.Toast("重新加载失败：" + errText)
				}
			})
			return
		}
		if snap != nil {
			s.bufMu.Lock()
			needFallback := !s.disposed.Load() && s.sessionGen == gen && s.reloadedCount == beforeReload
			s.bufMu.Unlock()
			if needFallback {
				s.enqueueEvent(gen, runner.SessionEvent{
					SessionID: sid,
					Kind:      runner.SessionEventReloaded,
					Snapshot:  snap,
				})
			}
		}
	}()
}

// ResolveApproval disables the approval buttons immediately on the UI thread
// and submits the user's decision on a background goroutine.
func (s *ChatState) ResolveApproval(approvalID string, dec agent.ApprovalDecision) {
	if s.disposed.Load() || approvalID == "" {
		return
	}
	row := s.findApprovalRow(approvalID)
	if row != nil {
		ap := row.Approval.Peek()
		if ap.Submitting || ap.Status != timeline.ApprovalPending {
			return
		}
		ap.Submitting = true
		row.Approval.Set(ap)
	}

	sid := s.SessionID.Peek()
	if sid == "" || s.runner == nil {
		if row != nil {
			ap := row.Approval.Peek()
			ap.Submitting = false
			row.Approval.Set(ap)
		}
		return
	}
	s.bufMu.Lock()
	gen := s.sessionGen
	s.bufMu.Unlock()

	go func() {
		err := s.runner.ResolveApproval(sid, approvalID, dec)
		if err != nil && !errors.Is(err, runner.ErrApprovalNotFound) {
			errText := err.Error()
			s.postUI(gen, func() {
				if r := s.findApprovalRow(approvalID); r != nil {
					ap := r.Approval.Peek()
					if ap.Status == timeline.ApprovalPending {
						ap.Submitting = false
						r.Approval.Set(ap)
					}
				}
				if c := s.uiContext(); c != nil {
					c.Toast("审批提交失败：" + errText)
				}
			})
		}
	}()
}

// ToggleExpanded flips row's expanded state and caches it by row ID across reloads.
func (s *ChatState) ToggleExpanded(row *TimelineRow) {
	if row == nil || s.disposed.Load() {
		return
	}
	next := !row.Expanded.Peek()
	row.Expanded.Set(next)
	s.expandedCache[row.ID] = next
}

func (s *ChatState) findApprovalRow(approvalID string) *TimelineRow {
	if r, ok := s.rowIndex["approval:"+approvalID]; ok {
		return r
	}
	for _, r := range s.Items.Peek() {
		if r.Kind == timeline.ItemApproval && r.Approval.Peek().ApprovalID == approvalID {
			return r
		}
	}
	return nil
}

func (s *ChatState) uiContext() *ui.Context {
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	return s.ctx
}

func (s *ChatState) postUI(gen uint64, fn func()) {
	if s.disposed.Load() || fn == nil {
		return
	}
	s.bufMu.Lock()
	c := s.ctx
	if s.disposed.Load() || s.sessionGen != gen || c == nil {
		s.bufMu.Unlock()
		return
	}
	s.bufMu.Unlock()

	c.Post(func() {
		if s.disposed.Load() {
			return
		}
		s.bufMu.Lock()
		valid := s.sessionGen == gen
		s.bufMu.Unlock()
		if !valid {
			return
		}
		fn()
	})
}

func (s *ChatState) isStale(gen uint64) bool {
	if s.disposed.Load() {
		return true
	}
	s.bufMu.Lock()
	stale := s.sessionGen != gen
	s.bufMu.Unlock()
	return stale
}

func (s *ChatState) enqueueInitialSnapshot(gen uint64, snap *runner.SessionSnapshot) {
	if snap == nil || s.disposed.Load() {
		return
	}
	s.bufMu.Lock()
	if s.disposed.Load() || s.sessionGen != gen {
		s.bufMu.Unlock()
		return
	}
	s.pendingReset = snap
	s.pendingDeleted = false
	s.stopTimerLocked()
	c := s.ctx
	if c == nil {
		s.bufMu.Unlock()
		return
	}
	s.flushScheduled = true
	s.bufMu.Unlock()

	c.Post(func() { s.flush(gen) })
}

func (s *ChatState) enqueueEvent(gen uint64, ev runner.SessionEvent) {
	if s.disposed.Load() {
		return
	}
	s.bufMu.Lock()
	if s.disposed.Load() || s.sessionGen != gen {
		s.bufMu.Unlock()
		return
	}

	immediate := false
	switch ev.Kind {
	case runner.SessionEventDeleted:
		s.pendingDeleted = true
		immediate = true
	case runner.SessionEventReloaded:
		if ev.Snapshot != nil {
			s.reloadedCount++
			s.pendingReset = ev.Snapshot
			s.pendingResetPatch = nil
			s.pendingOrder = nil
			clear(s.pendingItems)
			s.hasUsage = false
			s.hasQueue = false
			s.hasStatus = false
			s.hasConflict = !ev.Snapshot.Status.HasConflict
			s.latestConflict = ""
			s.pendingDeleted = false
			immediate = true
		}
	case runner.SessionEventConflict:
		s.hasConflict = true
		s.latestConflict = ev.Message
		immediate = true
	case runner.SessionEventStatus:
		if ev.Status != nil {
			s.hasStatus = true
			s.latestStatus = *ev.Status
			if ev.Status.State != runner.StateRunning || ev.Status.HasConflict {
				immediate = true
			}
		}
	case runner.SessionEventPatch:
		if ev.Patch != nil {
			s.hasUsage = true
			s.latestUsage = ev.Patch.Usage
			s.hasQueue = true
			s.latestQueue = ev.Patch.Queue
			if ev.Patch.Op == timeline.OpReset {
				s.pendingResetPatch = ev.Patch
				s.pendingOrder = nil
				clear(s.pendingItems)
				immediate = true
			} else if ev.Patch.Item != nil {
				it := timeline.CloneItem(*ev.Patch.Item)
				if prev, exists := s.pendingItems[it.ID]; exists {
					op := prev.op
					if op != timeline.OpAppend {
						op = ev.Patch.Op
					}
					s.pendingItems[it.ID] = pendingItemOp{op: op, item: it}
				} else {
					s.pendingOrder = append(s.pendingOrder, it.ID)
					s.pendingItems[it.ID] = pendingItemOp{op: ev.Patch.Op, item: it}
				}
				if isImmediateItem(it) {
					immediate = true
				}
			}
		}
	}

	if !s.hasPendingLocked() {
		s.bufMu.Unlock()
		return
	}
	c := s.ctx
	if c == nil {
		s.bufMu.Unlock()
		return
	}

	if immediate {
		s.stopTimerLocked()
		s.flushScheduled = true
		s.bufMu.Unlock()
		c.Post(func() { s.flush(gen) })
		return
	}

	if !s.flushScheduled {
		s.flushScheduled = true
		interval := s.coalesceInterval
		s.flushTimer = time.AfterFunc(interval, func() {
			s.triggerTimerFlush(gen)
		})
	}
	s.bufMu.Unlock()
}

func (s *ChatState) triggerTimerFlush(gen uint64) {
	if s.disposed.Load() {
		return
	}
	s.bufMu.Lock()
	c := s.ctx
	if s.disposed.Load() || s.sessionGen != gen || c == nil {
		s.flushScheduled = false
		s.flushTimer = nil
		s.bufMu.Unlock()
		return
	}
	s.flushTimer = nil
	s.bufMu.Unlock()

	c.Post(func() { s.flush(gen) })
}

func (s *ChatState) flush(gen uint64) {
	if s.disposed.Load() {
		return
	}
	s.bufMu.Lock()
	if s.disposed.Load() || s.sessionGen != gen {
		s.flushScheduled = false
		s.bufMu.Unlock()
		return
	}

	batch := flushedBatch{
		deleted:     s.pendingDeleted,
		resetSnap:   s.pendingReset,
		resetPatch:  s.pendingResetPatch,
		order:       s.pendingOrder,
		items:       s.pendingItems,
		hasUsage:    s.hasUsage,
		usage:       s.latestUsage,
		hasQueue:    s.hasQueue,
		queue:       s.latestQueue,
		hasStatus:   s.hasStatus,
		status:      s.latestStatus,
		hasConflict: s.hasConflict,
		conflict:    s.latestConflict,
	}

	s.flushScheduled = false
	s.stopTimerLocked()
	s.pendingDeleted = false
	s.pendingReset = nil
	s.pendingResetPatch = nil
	s.pendingOrder = nil
	s.pendingItems = make(map[string]pendingItemOp)
	s.hasUsage = false
	s.hasQueue = false
	s.hasStatus = false
	s.hasConflict = false
	s.latestConflict = ""
	s.bufMu.Unlock()

	if batch.deleted {
		s.clearSessionUI()
		return
	}

	if batch.resetSnap != nil {
		s.applySnapshotUI(gen, batch.resetSnap)
	}
	if batch.resetPatch != nil && batch.resetPatch.Snapshot != nil {
		s.resetTimelineUI(gen, batch.resetPatch.Snapshot.Items)
		s.Usage.Set(batch.resetPatch.Usage)
		s.Queue.Set(batch.resetPatch.Queue)
	}

	if len(batch.order) > 0 {
		var appended []*TimelineRow
		for _, id := range batch.order {
			entry, ok := batch.items[id]
			if !ok {
				continue
			}
			if existing, exists := s.rowIndex[id]; exists {
				s.updateRow(gen, existing, entry.item)
				continue
			}
			row := s.newRow(gen, entry.item)
			s.rowIndex[id] = row
			appended = append(appended, row)
		}
		if len(appended) > 0 {
			s.Items.Update(func(xs []*TimelineRow) []*TimelineRow {
				out := slices.Clone(xs)
				return append(out, appended...)
			})
		}
	}

	if batch.hasUsage {
		s.Usage.Set(batch.usage)
	}
	if batch.hasQueue {
		s.Queue.Set(batch.queue)
	}
	if batch.hasStatus {
		s.Status.Set(batch.status)
		if batch.status.Model != "" {
			s.Model.Set(batch.status.Model)
		}
		if batch.status.ThinkingLevel != "" {
			s.Thinking.Set(batch.status.ThinkingLevel)
		}
		if batch.status.HasConflict && s.ConflictMsg.Peek() == "" {
			if batch.hasConflict && batch.conflict != "" {
				s.ConflictMsg.Set(batch.conflict)
			} else {
				s.ConflictMsg.Set("会话在外部被修改，请重新加载以同步最新内容。")
			}
		}
	}
	if batch.hasConflict {
		s.ConflictMsg.Set(batch.conflict)
	}
}

func (s *ChatState) clearSessionUI() {
	s.SessionID.Set("")
	s.Title.Set("")
	s.Cwd.Set("")
	s.Model.Set("")
	s.Provider.Set("")
	s.Thinking.Set("")
	s.Status.Set(runner.SessionStatus{State: runner.StateIdle})
	s.Usage.Set(timeline.UsageSnapshot{})
	s.Queue.Set(timeline.QueueState{})
	s.ConflictMsg.Set("")
	clear(s.rowIndex)
	s.Items.Set(nil)
}

func (s *ChatState) applySnapshotUI(gen uint64, snap *runner.SessionSnapshot) {
	s.SessionID.Set(snap.SessionID)
	s.Title.Set(snap.Title)
	s.Cwd.Set(snap.Cwd)
	s.Model.Set(snap.Model)
	s.Provider.Set(snap.Provider)
	s.Thinking.Set(snap.ThinkingLevel)
	s.Status.Set(snap.Status)
	s.Usage.Set(snap.Timeline.Usage)
	s.Queue.Set(snap.Timeline.Queue)
	if snap.Status.HasConflict {
		if s.ConflictMsg.Peek() == "" {
			s.ConflictMsg.Set("会话在外部被修改，请重新加载以同步最新内容。")
		}
	} else {
		s.ConflictMsg.Set("")
	}
	s.resetTimelineUI(gen, snap.Timeline.Items)
	if s.opts.OnSessionSynced != nil {
		s.opts.OnSessionSynced(snap)
	}
}

func (s *ChatState) resetTimelineUI(gen uint64, items []timeline.Item) {
	clear(s.rowIndex)
	rows := make([]*TimelineRow, 0, len(items))
	for _, item := range items {
		row := s.newRow(gen, item)
		s.rowIndex[row.ID] = row
		rows = append(rows, row)
	}
	s.Items.Set(rows)
}

func (s *ChatState) newRow(gen uint64, item timeline.Item) *TimelineRow {
	row := &TimelineRow{
		ID:       item.ID,
		Kind:     item.Kind,
		Text:     ui.NewSignal(""),
		Done:     ui.NewSignal(true),
		Expanded: ui.NewSignal(s.expandedCache[item.ID]),
		ShowFull: ui.NewSignal(false),
		Meta:     ui.NewSignal(""),
		Notice:   ui.NewSignal(timeline.NoticeItem{}),
		Tool:     ui.NewSignal(ToolRowState{}),
		Approval: ui.NewSignal(ApprovalRowState{}),
		Images:   ui.NewSignalFunc([]*DecodedImage(nil), nil),
	}
	s.populateRow(gen, row, item, false)
	return row
}

func (s *ChatState) updateRow(gen uint64, row *TimelineRow, item timeline.Item) {
	s.populateRow(gen, row, item, true)
}

func (s *ChatState) populateRow(gen uint64, row *TimelineRow, item timeline.Item, isUpdate bool) {
	switch item.Kind {
	case timeline.ItemUser:
		if item.User == nil {
			return
		}
		row.Text.Set(item.User.Text)
		row.Done.Set(true)
		row.Meta.Set(item.User.Queued)
		if len(item.User.Images) > 0 && (!isUpdate || len(row.Images.Peek()) != len(item.User.Images)) {
			placeholders := make([]*DecodedImage, len(item.User.Images))
			for i, ref := range item.User.Images {
				placeholders[i] = &DecodedImage{
					ID:       strconv.Itoa(i),
					MIMEType: ref.MIMEType,
					Data:     ref.Data,
				}
			}
			row.Images.Set(placeholders)
			refsCopy := append([]timeline.ImageRef(nil), item.User.Images...)
			go s.decodeRowImages(gen, row, refsCopy)
		}

	case timeline.ItemThinking:
		if item.Thinking == nil {
			return
		}
		row.Text.Set(item.Thinking.Text)
		row.Done.Set(!item.Thinking.Streaming)
		if !item.Thinking.StartedAt.IsZero() && !item.Thinking.EndedAt.IsZero() {
			row.Meta.Set(FormatThinkingDuration(item.Thinking.EndedAt.Sub(item.Thinking.StartedAt)))
		}
		// Never overwrite row.Expanded on updates — user toggle wins.

	case timeline.ItemAssistant:
		if item.Assistant == nil {
			return
		}
		row.Text.Set(item.Assistant.Text)
		row.Done.Set(!item.Assistant.Streaming)
		model := item.Assistant.Model
		if !item.Assistant.Streaming && model == "" {
			model = s.Model.Peek()
		}
		if model != "" {
			row.Meta.Set(model)
		}

	case timeline.ItemToolCall:
		if item.ToolCall == nil {
			return
		}
		tc := item.ToolCall
		output := tc.PartialOutput
		if tc.FinalOutput != "" || tc.Status == timeline.ToolCompleted || tc.Status == timeline.ToolError {
			output = tc.FinalOutput
		}
		row.Tool.Set(ToolRowState{
			ToolCallID:       tc.ToolCallID,
			ToolName:         tc.ToolName,
			Summary:          ExtractToolSummary(tc.ToolName, tc.Arguments),
			Arguments:        FormatJSONArgs(tc.Arguments),
			Output:           output,
			SubagentActivity: tc.SubagentActivity,
			SubagentTokens:   tc.SubagentTokens,
			Status:           tc.Status,
			IsError:          tc.IsError,
			StartedAt:        tc.StartedAt,
			EndedAt:          tc.EndedAt,
		})
		// Never overwrite row.Expanded on updates — user toggle wins.

	case timeline.ItemApproval:
		if item.Approval == nil {
			return
		}
		ap := item.Approval
		submitting := false
		if isUpdate && ap.Status == timeline.ApprovalPending {
			submitting = row.Approval.Peek().Submitting
		}
		row.Approval.Set(ApprovalRowState{
			ApprovalID: ap.ApprovalID,
			ToolCallID: ap.ToolCallID,
			ToolName:   ap.ToolName,
			Summary:    ap.Summary,
			Arguments:  FormatJSONArgs(ap.Arguments),
			WorkingDir: ap.WorkingDir,
			Status:     ap.Status,
			Scope:      ap.Scope,
			Reason:     ap.Reason,
			Submitting: submitting,
		})

	case timeline.ItemNotice:
		if item.Notice == nil {
			return
		}
		row.Notice.Set(*item.Notice)
	}
}

func (s *ChatState) decodeRowImages(gen uint64, row *TimelineRow, refs []timeline.ImageRef) {
	for i, ref := range refs {
		if s.isStale(gen) {
			return
		}
		raw, err := base64.StdEncoding.DecodeString(ref.Data)
		var src ui.ImageSource
		failed := false
		if err != nil {
			failed = true
		} else {
			decoded, decErr := ui.DecodeImage(raw)
			if decErr != nil || decoded == nil {
				failed = true
			} else {
				src = decoded
			}
		}
		idx := i
		s.postUI(gen, func() {
			cur := row.Images.Peek()
			if idx >= len(cur) {
				return
			}
			next := slices.Clone(cur)
			cp := *next[idx]
			cp.Source = src
			cp.Decoded = true
			cp.Failed = failed
			next[idx] = &cp
			row.Images.Set(next)
		})
	}
}

func isImmediateItem(it timeline.Item) bool {
	switch it.Kind {
	case timeline.ItemApproval, timeline.ItemNotice, timeline.ItemUser:
		return true
	case timeline.ItemToolCall:
		return it.ToolCall == nil || it.ToolCall.Status != timeline.ToolRunning
	case timeline.ItemAssistant:
		return it.Assistant != nil && !it.Assistant.Streaming
	case timeline.ItemThinking:
		return it.Thinking != nil && !it.Thinking.Streaming
	default:
		return false
	}
}

func (s *ChatState) hasPendingLocked() bool {
	return s.pendingDeleted ||
		s.pendingReset != nil ||
		s.pendingResetPatch != nil ||
		len(s.pendingOrder) > 0 ||
		s.hasUsage ||
		s.hasQueue ||
		s.hasStatus ||
		s.hasConflict
}

func (s *ChatState) stopTimerLocked() {
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
}

func (s *ChatState) clearPendingLocked() {
	s.flushScheduled = false
	s.pendingDeleted = false
	s.pendingReset = nil
	s.pendingResetPatch = nil
	s.pendingOrder = nil
	clear(s.pendingItems)
	s.hasUsage = false
	s.hasQueue = false
	s.hasStatus = false
	s.hasConflict = false
	s.latestConflict = ""
}
