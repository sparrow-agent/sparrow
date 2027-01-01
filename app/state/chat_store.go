// Package state provides UI-thread reactive state bridges between core/runner
// and MyGo views.
package state

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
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
	SwitchBranch(ctx context.Context, sessionID, targetLeafID string, withSummary bool) (*runner.SessionSnapshot, error)
	EditFromEntry(ctx context.Context, sessionID, userEntryID string, req runner.SendRequest, withSummary bool) error
	ForkSession(ctx context.Context, sessionID, fromEntryID string, opts session.ForkOptions) (*session.Summary, error)
	ExportSessionToFile(ctx context.Context, sessionID, outPath string, opts session.ExportOptions) error
	ResolveApproval(sessionID, approvalID string, dec agent.ApprovalDecision) error
	Subscribe(sessionID string, fn func(runner.SessionEvent)) func()
	SubscribeSnapshot(sessionID string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error)
	PinSession(ownerID, sessionID string)
	UnpinOwner(ownerID string)
}

var _ ChatRunner = (*runner.SessionManager)(nil)

type flushTimer interface {
	Stop() bool
}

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
	ErrorMsg   string
}

// ToolRowState holds reactive fields for a tool call card.
type ToolRowState struct {
	ReviewPath, ReviewReason, ReviewSession, ReviewDir string
	ToolCallID                                         string
	ToolName                                           string
	Summary                                            string
	Arguments                                          string
	Output                                             string
	SubagentActivity                                   string
	SubagentTokens                                     int
	Status                                             timeline.ToolStatus
	IsError                                            bool
	StartedAt                                          time.Time
	EndedAt                                            time.Time
}

// TimelineRow is a ui.List row object with immutable identity (ID, Kind) and
// fine-grained per-field Signals so streaming updates never rebuild the list.
type TimelineRow struct {
	terminalParts []string
	referenceHint string
	ID            string
	Kind          timeline.ItemKind

	EntryID       *ui.Signal[string]
	Branch        *ui.Signal[*timeline.BranchPoint]
	ExtraBranches *ui.Signal[[]timeline.BranchPoint]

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
	CoalesceInterval   time.Duration
	OnMissingCwd       func(sessionID string, err *session.MissingCwdError)
	OnSessionSynced    func(snap *runner.SessionSnapshot)
	OnStatusSynced     func(status runner.SessionStatus)
	OnSessionDeleted   func(sessionID string)
	OnSessionForked    func(summary *session.Summary)
	OnStartBranchEdit  func(target *BranchEditTarget)
	OnCancelBranchEdit func(restoreDraft bool)
}

type pendingItemOp struct {
	op   timeline.PatchOp
	item timeline.Item
}

type flushedBatch struct {
	deleted     bool
	deletedSID  string
	resetSnap   *runner.SessionSnapshot
	resetPatch  *timeline.Patch
	order       []string
	items       map[string]pendingItemOp
	treeUpdate  *runner.TreeUpdate
	hasUsage    bool
	usage       timeline.UsageSnapshot
	hasQueue    bool
	queue       timeline.QueueState
	hasStatus   bool
	status      runner.SessionStatus
	hasConflict bool
	conflict    string
}

// gatedSub buffers live events delivered between SubscribeSnapshot registration
// and session commit so they never flush onto the previous session's UI.
type gatedSub struct {
	mu        sync.Mutex
	committed bool
	canceled  bool
	gen       uint64
	buffered  []runner.SessionEvent
	target    *ChatState
}

func (g *gatedSub) handle(ev runner.SessionEvent) {
	g.mu.Lock()
	if g.canceled {
		g.mu.Unlock()
		return
	}
	if !g.committed {
		g.buffered = append(g.buffered, ev)
		g.mu.Unlock()
		return
	}
	gen := g.gen
	g.mu.Unlock()
	g.target.enqueueEvent(gen, ev)
}

func (g *gatedSub) cancel() {
	g.mu.Lock()
	g.canceled = true
	g.buffered = nil
	g.mu.Unlock()
}

var nextOwner atomic.Uint64

// ChatState bridges a single active runner session to MyGo reactive Signals
// using c.Post and 16ms frame-level coalescing for high-frequency deltas.
type ChatState struct {
	// RouteOpen runs before a UI navigation starts. True means another window handled it.
	RouteOpen        func(id, approval string) bool
	RouteTree        func(string, *TreeTarget) bool
	opening          string // protected by bufMu
	ownerID          string
	SessionID        *ui.Signal[string]
	Title            *ui.Signal[string]
	Cwd              *ui.Signal[string]
	CwdInfo          os.FileInfo
	Model            *ui.Signal[string]
	Provider         *ui.Signal[string]
	Thinking         *ui.Signal[string]
	Status           *ui.Signal[runner.SessionStatus]
	Usage            *ui.Signal[timeline.UsageSnapshot]
	Queue            *ui.Signal[timeline.QueueState]
	ConflictMsg      *ui.Signal[string]
	Items            *ui.Signal[[]*TimelineRow]
	CurrentLeafID    *ui.Signal[string]
	Tree             *ui.Signal[timeline.TreeSnapshot]
	BranchSwitching  *ui.Signal[bool]
	EditingBranch    *ui.Signal[*BranchEditTarget]
	EditWithSummary  *ui.Signal[bool]
	ScrollToApproval *ui.Signal[ApprovalScrollRequest]

	runner            ChatRunner
	opts              ChatStateOptions
	afterFunc         func(time.Duration, func()) flushTimer
	approvalScrollMu  sync.Mutex
	approvalScrollSeq uint64
	pendingApproval   *ApprovalScrollRequest

	baseCtx    context.Context
	baseCancel context.CancelFunc

	// UI-thread only state.
	rowIndex       map[string]*TimelineRow
	expandedCache  map[string]bool
	submittingEdit bool
	beforeSnapFn   func(prevSessionID, prevLeafID string)

	disposed atomic.Bool

	// Lock ordering: pinMu -> bufMu -> gatedSub.mu.
	// Never hold bufMu while calling runner methods, c.Post, or unsub().
	pinMu           sync.Mutex
	pinnedSessionID string

	bufMu              sync.Mutex
	ctx                *ui.Context
	openGen            uint64
	sessionGen         uint64
	sessionOpenGen     uint64
	activeSessionID    string
	displayedSessionID string
	displayedGen       uint64
	baselineEpoch      uint64
	baselineSeq        uint64
	reloadedCount      uint64
	unsub              func()
	coalesceInterval   time.Duration
	flushScheduled     bool
	flushTimer         flushTimer
	pendingReset       *runner.SessionSnapshot
	pendingResetPatch  *timeline.Patch
	pendingTreeUpdate  *runner.TreeUpdate
	pendingOrder       []string
	pendingItems       map[string]pendingItemOp
	hasUsage           bool
	latestUsage        timeline.UsageSnapshot
	hasQueue           bool
	latestQueue        timeline.QueueState
	hasStatus          bool
	latestStatus       runner.SessionStatus
	hasConflict        bool
	latestConflict     string
	pendingDeleted     bool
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
		ownerID:          strconv.FormatUint(nextOwner.Add(1), 10),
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
		CurrentLeafID:    ui.NewSignal(""),
		Tree:             ui.NewSignalFunc(timeline.TreeSnapshot{}, nil),
		BranchSwitching:  ui.NewSignal(false),
		EditingBranch:    ui.NewSignal[*BranchEditTarget](nil),
		EditWithSummary:  ui.NewSignal(false),
		ScrollToApproval: ui.NewSignal(ApprovalScrollRequest{}),
		runner:           r,
		opts:             opts,
		afterFunc:        func(d time.Duration, fn func()) flushTimer { return time.AfterFunc(d, fn) },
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

// Dispose cancels pending operations, unsubscribes from the runner, releases
// the pin held by this ChatState, and drops any late c.Post callbacks. Idempotent.
func (s *ChatState) Dispose() {
	if !s.disposed.CompareAndSwap(false, true) {
		return
	}
	s.baseCancel()

	s.bufMu.Lock()
	s.openGen++
	s.opening = ""
	s.sessionGen++
	s.activeSessionID = ""
	s.displayedSessionID = ""
	s.displayedGen = s.sessionGen
	s.baselineEpoch = 0
	s.baselineSeq = 0
	unsub := s.unsub
	s.unsub = nil
	s.stopTimerLocked()
	s.clearPendingLocked()
	s.bufMu.Unlock()

	if unsub != nil {
		unsub()
	}

	s.pinMu.Lock()
	if s.runner != nil && s.pinnedSessionID != "" {
		s.runner.UnpinOwner(s.ownerID)
		s.pinnedSessionID = ""
	}
	s.pinMu.Unlock()
}

// CancelPendingOpen invalidates any in-flight OpenAndBind call so a newer
// Create/Fork navigation intent cannot be overwritten by a late open completion
// or missing-cwd prompt.
func (s *ChatState) CancelPendingOpen() {
	if s == nil || s.disposed.Load() {
		return
	}
	s.bufMu.Lock()
	prevGen := s.openGen
	s.openGen++
	s.opening = ""
	s.bufMu.Unlock()
	s.clearPendingApprovalUpToGen(prevGen)
}

// EnterNewDraft detaches from the current session and resets the timeline view
// to the clean cold-launch draft state without disposing ChatState or losing
// any saved drafts in ComposerState.
func (s *ChatState) EnterNewDraft() {
	if s == nil || s.disposed.Load() {
		return
	}
	s.bufMu.Lock()
	s.openGen++
	s.opening = ""
	s.sessionGen++
	s.activeSessionID = ""
	s.displayedSessionID = ""
	s.displayedGen = s.sessionGen
	s.baselineEpoch = 0
	s.baselineSeq = 0
	unsub := s.unsub
	s.unsub = nil
	s.stopTimerLocked()
	s.clearPendingLocked()
	s.bufMu.Unlock()

	if unsub != nil {
		unsub()
	}

	s.pinMu.Lock()
	if s.runner != nil && s.pinnedSessionID != "" {
		s.runner.UnpinOwner(s.ownerID)
		s.pinnedSessionID = ""
	}
	s.pinMu.Unlock()

	s.ClearPendingApprovalTarget()
	s.submittingEdit = false
	clear(s.rowIndex)
	s.SessionID.Set("")
	s.Title.Set("")
	s.CwdInfo = nil
	s.Cwd.Set("")
	s.Model.Set("")
	s.Provider.Set("")
	s.Thinking.Set("")
	s.Status.Set(runner.SessionStatus{State: runner.StateIdle})
	s.Usage.Set(timeline.UsageSnapshot{})
	s.Queue.Set(timeline.QueueState{})
	s.ConflictMsg.Set("")
	s.Items.Set(nil)
	s.CurrentLeafID.Set("")
	s.Tree.Set(timeline.TreeSnapshot{})
	s.BranchSwitching.Set(false)
	s.EditingBranch.Set(nil)
}

// OpenAndBind switches to sessionID asynchronously. The currently active
// session remains subscribed and intact until sessionID opens successfully and
// atomically commits its SubscribeSnapshot baseline.
func (s *ChatState) OpenAndBind(sessionID string, opts runner.OpenOptions) {
	s.openAndBind(sessionID, opts, false, "")
}

// OpenAndScrollToApproval switches to sessionID asynchronously and atomically
// binds a deferred scroll target for approvalID to this open's generation.
// Scrolling is emitted only after sessionID's snapshot commits its Items.
func (s *ChatState) OpenAndScrollToApproval(sessionID, approvalID string, opts runner.OpenOptions) {
	if s.disposed.Load() || s.runner == nil || sessionID == "" {
		return
	}
	s.openAndBind(sessionID, opts, true, approvalID)
}

// ScrollToApprovalOrOpen cancels any in-flight open atomically under bufMu and
// scrolls immediately when sessionID is already both active and displayed;
// otherwise it opens sessionID and scrolls after its snapshot commits.
func (s *ChatState) ScrollToApprovalOrOpen(sessionID, approvalID string, opts runner.OpenOptions) {
	if s == nil || s.disposed.Load() || sessionID == "" {
		return
	}
	s.bufMu.Lock()
	sameDisplayed := s.sessionGen == s.displayedGen &&
		s.activeSessionID == s.displayedSessionID &&
		s.displayedSessionID == sessionID
	if sameDisplayed {
		prevGen := s.openGen
		s.openGen++
		s.opening = ""
		s.bufMu.Unlock()
		s.clearPendingApprovalUpToGen(prevGen)
		s.RequestScrollToApprovalID(sessionID, approvalID, false)
		return
	}
	s.bufMu.Unlock()
	s.OpenAndScrollToApproval(sessionID, approvalID, opts)
}

func (s *ChatState) openAndBind(sessionID string, opts runner.OpenOptions, wantScroll bool, scrollApprovalID string) {
	if s.disposed.Load() || s.runner == nil {
		return
	}

	if opts.Expected != nil && s.RouteTree != nil {
		if s.RouteTree(sessionID, opts.Expected) {
			return
		}
	} else if s.RouteOpen != nil && s.RouteOpen(sessionID, scrollApprovalID) {
		return
	}
	s.bufMu.Lock()
	s.openGen++
	s.opening = sessionID
	myOpenGen := s.openGen
	s.bufMu.Unlock()

	s.approvalScrollMu.Lock()
	if wantScroll {
		s.approvalScrollSeq++
		req := ApprovalScrollRequest{
			Seq:        s.approvalScrollSeq,
			SessionID:  sessionID,
			ApprovalID: scrollApprovalID,
			OpenGen:    myOpenGen,
		}
		s.pendingApproval = &req
	} else {
		s.pendingApproval = nil
	}
	s.approvalScrollMu.Unlock()

	go func() {
		release := func() {
			s.bufMu.Lock()
			if s.openGen == myOpenGen {
				s.opening = ""
			}
			s.bufMu.Unlock()
		}
		var consume func() bool
		snap, err := s.runner.OpenSession(s.baseCtx, sessionID, opts)
		if err == nil && opts.Expected != nil {
			if snap == nil {
				err = errors.New("会话不可用")
			} else {
				consume, err = opts.Expected.Handoff(s.baseCtx, snap.Cwd)
			}
		}
		if err != nil {
			release()
			s.clearPendingApprovalForGen(myOpenGen)
			if s.isOpenStale(myOpenGen) {
				return
			}
			var missingErr *session.MissingCwdError
			if opts.Expected == nil && errors.As(err, &missingErr) {
				s.postOpenUI(myOpenGen, func() {
					if s.opts.OnMissingCwd != nil {
						s.opts.OnMissingCwd(sessionID, missingErr)
					}
				})
				return
			}
			errText := err.Error()
			s.postOpenUI(myOpenGen, func() {
				if c := s.uiContext(); c != nil {
					c.Toast("打开会话失败：" + errText)
				}
			})
			return
		}

		if s.isOpenStale(myOpenGen) {
			s.clearPendingApprovalForGen(myOpenGen)
			return
		}

		// In a multi-window host commit ownership and the displayed snapshot in
		// one UI turn. No live subscription is held by a discarded UI callback.
		if s.RouteOpen != nil {
			s.postOpenUI(myOpenGen, func() {
				defer release()
				if consume != nil && !consume() {
					s.uiContext().Toast("工作树已变化，请刷新")
					return
				}
				s.subscribeOpened(sessionID, myOpenGen, true, opts.Expected)
			})
			return
		}
		defer release()
		if consume != nil && !consume() {
			return
		}
		s.subscribeOpened(sessionID, myOpenGen, false, opts.Expected)
	}()
}

func (s *ChatState) subscribeOpened(sessionID string, myOpenGen uint64, syncUI bool, expected *TreeTarget) {
	g := &gatedSub{target: s}
	snap, unsub, subErr := s.runner.SubscribeSnapshot(sessionID, g.handle)
	if subErr == nil && expected != nil && snap != nil && snap.Cwd != expected.Tree.Path {
		subErr = fmt.Errorf("会话实际目录为 %q，请刷新工作树", snap.Cwd)
		if unsub != nil {
			unsub()
		}
	}
	if subErr != nil {
		g.cancel()
		s.clearPendingApprovalForGen(myOpenGen)
		errText := subErr.Error()
		s.postOpenUI(myOpenGen, func() {
			if c := s.uiContext(); c != nil {
				c.Toast("打开会话失败：" + errText)
			}
		})
		return
	}
	if snap == nil {
		g.cancel()
		if unsub != nil {
			unsub()
		}
		s.clearPendingApprovalForGen(myOpenGen)
		s.postOpenUI(myOpenGen, func() {
			if c := s.uiContext(); c != nil {
				c.Toast("打开会话失败：空会话快照")
			}
		})
		return
	}
	s.commitSession(myOpenGen, sessionID, snap, unsub, g, syncUI)

}

// BindExisting attaches synchronously to an already-open session snapshot
// (e.g. after CreateSession or in tests), subscribing to subsequent live events.
func (s *ChatState) BindExisting(snap *runner.SessionSnapshot) {
	if s.disposed.Load() || snap == nil {
		return
	}

	if s.RouteOpen != nil && s.RouteOpen(snap.SessionID, "") {
		return
	}
	s.bufMu.Lock()
	s.openGen++
	s.opening = ""
	myOpenGen := s.openGen
	s.bufMu.Unlock()

	if s.runner != nil {
		g := &gatedSub{target: s}
		liveSnap, unsub, err := s.runner.SubscribeSnapshot(snap.SessionID, g.handle)
		if err != nil || liveSnap == nil {
			g.cancel()
			if unsub != nil {
				unsub()
			}
			if c := s.uiContext(); c != nil {
				if err != nil {
					c.Toast("订阅会话失败：" + err.Error())
				} else {
					c.Toast("订阅会话失败：空会话快照")
				}
			}
			return
		}
		s.commitSession(myOpenGen, liveSnap.SessionID, liveSnap, unsub, g, true)
		return
	}

	s.commitSession(myOpenGen, snap.SessionID, snap, nil, nil, true)
}

func (s *ChatState) commitSession(expectedOpenGen uint64, sessionID string, snap *runner.SessionSnapshot, unsub func(), g *gatedSub, flushSync bool) bool {
	if snap == nil {
		if g != nil {
			g.cancel()
		}
		if unsub != nil {
			unsub()
		}
		return false
	}

	s.bufMu.Lock()
	if s.disposed.Load() || (expectedOpenGen != 0 && s.openGen != expectedOpenGen) {
		s.bufMu.Unlock()
		if g != nil {
			g.cancel()
		}
		if unsub != nil {
			unsub()
		}
		return false
	}

	oldUnsub := s.unsub
	s.unsub = unsub
	s.sessionGen++
	gen := s.sessionGen
	s.sessionOpenGen = expectedOpenGen
	s.activeSessionID = sessionID
	s.baselineEpoch = snap.Epoch
	s.baselineSeq = snap.Seq
	s.stopTimerLocked()
	s.clearPendingLocked()
	s.pendingReset = snap

	if g != nil {
		g.mu.Lock()
		buffered := g.buffered
		g.buffered = nil
		g.committed = true
		g.gen = gen
		g.mu.Unlock()
		for _, ev := range buffered {
			s.mergeEventLocked(ev)
		}
	}

	c := s.ctx
	if !flushSync && c != nil {
		s.flushScheduled = true
	}
	s.bufMu.Unlock()

	if oldUnsub != nil {
		oldUnsub()
	}

	s.syncPinned(gen, sessionID)

	if flushSync {
		s.flush(gen)
		return true
	}
	if c != nil {
		c.Post(func() { s.flush(gen) })
	}
	return true
}

// ApplySnapshot writes a full session snapshot directly on the UI thread.
func (s *ChatState) ApplySnapshot(snap *runner.SessionSnapshot) {
	if s.disposed.Load() || snap == nil {
		return
	}
	s.bufMu.Lock()
	s.activeSessionID = snap.SessionID
	s.displayedSessionID = snap.SessionID
	s.displayedGen = s.sessionGen
	s.baselineEpoch = snap.Epoch
	s.baselineSeq = snap.Seq
	gen := s.sessionGen
	s.bufMu.Unlock()
	s.applySnapshotUI(gen, snap)
}

// DisplayedSessionID returns the currently displayed and committed session ID,
// matching the stale-commit guard used by ReloadCurrent and ResolveApproval.
func (s *ChatState) DisplayedSessionID() (string, bool) {
	if s == nil || s.disposed.Load() {
		return "", false
	}
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	if s.disposed.Load() || s.sessionGen != s.displayedGen || s.activeSessionID != s.displayedSessionID || s.displayedSessionID == "" {
		return "", false
	}
	return s.displayedSessionID, true
}

// ReloadCurrent reloads the active session from disk in a background goroutine.
func (s *ChatState) ReloadCurrent() {
	if s.disposed.Load() || s.runner == nil {
		return
	}
	s.bufMu.Lock()
	if s.sessionGen != s.displayedGen || s.activeSessionID != s.displayedSessionID {
		s.bufMu.Unlock()
		return
	}
	sid := s.displayedSessionID
	gen := s.displayedGen
	beforeReload := s.reloadedCount
	s.bufMu.Unlock()
	if sid == "" {
		return
	}

	go func() {
		snap, err := s.runner.ReloadSession(s.baseCtx, sid)
		if err != nil {
			if s.isStale(gen) {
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
			needFallback := !s.disposed.Load() && s.sessionGen == gen && s.activeSessionID == sid && s.reloadedCount == beforeReload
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

// ApprovalScrollRequest targets a specific pending approval card (or the first
// pending card in the active session when ApprovalID is empty), bound to a
// monotonic sequence and navigation generation.
type ApprovalScrollRequest struct {
	Seq          uint64
	SessionID    string
	ApprovalID   string
	OpenGen      uint64
	FromSnapshot bool
}

// RequestScrollToApproval asks the chat view to scroll to the first pending
// approval card in the currently displayed session.
func (s *ChatState) RequestScrollToApproval() {
	if s == nil || s.disposed.Load() {
		return
	}
	sid := s.SessionID.Peek()
	s.approvalScrollMu.Lock()
	s.approvalScrollSeq++
	seq := s.approvalScrollSeq
	s.pendingApproval = nil
	s.approvalScrollMu.Unlock()
	s.bufMu.Lock()
	gen := s.openGen
	s.bufMu.Unlock()
	s.ScrollToApproval.Set(ApprovalScrollRequest{
		Seq:       seq,
		SessionID: sid,
		OpenGen:   gen,
	})
}

// RequestScrollToApprovalID targets a specific approvalID in sessionID.
// When deferToSnapshot is true, scrolling waits until sessionID's snapshot commits.
func (s *ChatState) RequestScrollToApprovalID(sessionID, approvalID string, deferToSnapshot bool) {
	if s == nil || s.disposed.Load() || sessionID == "" {
		return
	}
	s.bufMu.Lock()
	gen := s.openGen
	s.bufMu.Unlock()
	s.approvalScrollMu.Lock()
	s.approvalScrollSeq++
	seq := s.approvalScrollSeq
	req := ApprovalScrollRequest{
		Seq:        seq,
		SessionID:  sessionID,
		ApprovalID: approvalID,
		OpenGen:    gen,
	}
	if deferToSnapshot {
		cp := req
		s.pendingApproval = &cp
		s.approvalScrollMu.Unlock()
		return
	}
	s.pendingApproval = nil
	s.approvalScrollMu.Unlock()
	s.ScrollToApproval.Set(req)
}

// DeferScrollToApproval marks that the next committed session snapshot should
// scroll to its first pending approval card (used when jumping across sessions).
func (s *ChatState) DeferScrollToApproval() {
	if s == nil || s.disposed.Load() {
		return
	}
	s.bufMu.Lock()
	gen := s.openGen
	s.bufMu.Unlock()
	s.approvalScrollMu.Lock()
	s.approvalScrollSeq++
	s.pendingApproval = &ApprovalScrollRequest{
		Seq:     s.approvalScrollSeq,
		OpenGen: gen,
	}
	s.approvalScrollMu.Unlock()
}

// ClearPendingApprovalTarget discards any deferred scroll-to-approval target.
func (s *ChatState) ClearPendingApprovalTarget() {
	if s == nil {
		return
	}
	s.approvalScrollMu.Lock()
	s.pendingApproval = nil
	s.approvalScrollMu.Unlock()
}

func (s *ChatState) clearPendingApprovalForGen(openGen uint64) {
	if s == nil {
		return
	}
	s.approvalScrollMu.Lock()
	if s.pendingApproval != nil && s.pendingApproval.OpenGen == openGen {
		s.pendingApproval = nil
	}
	s.approvalScrollMu.Unlock()
}

func (s *ChatState) clearPendingApprovalUpToGen(maxGen uint64) {
	if s == nil {
		return
	}
	s.approvalScrollMu.Lock()
	if s.pendingApproval != nil && s.pendingApproval.OpenGen <= maxGen {
		s.pendingApproval = nil
	}
	s.approvalScrollMu.Unlock()
}

func (s *ChatState) emitPendingApprovalScrollUI(sessionID string, openGen uint64) {
	if s == nil || sessionID == "" {
		return
	}
	s.approvalScrollMu.Lock()
	p := s.pendingApproval
	if p == nil {
		s.approvalScrollMu.Unlock()
		return
	}
	if p.SessionID != "" && p.SessionID != sessionID {
		if (p.OpenGen != 0 && p.OpenGen < openGen) || p.OpenGen == 0 {
			s.pendingApproval = nil
		}
		s.approvalScrollMu.Unlock()
		return
	}
	if p.OpenGen != 0 && openGen != 0 && p.OpenGen != openGen {
		if p.OpenGen < openGen {
			s.pendingApproval = nil
		}
		s.approvalScrollMu.Unlock()
		return
	}
	req := *p
	if req.SessionID == "" {
		req.SessionID = sessionID
	}
	req.FromSnapshot = true
	s.pendingApproval = nil
	s.approvalScrollMu.Unlock()
	s.ScrollToApproval.Set(req)
}

// RegisterBeforeSnapshot installs a UI-thread hook called right before a new
// session or branch snapshot replaces Items so views can capture scroll anchors.
func (s *ChatState) RegisterBeforeSnapshot(fn func(prevSessionID, prevLeafID string)) {
	if s == nil {
		return
	}
	s.beforeSnapFn = fn
}

// ConsumePendingApprovalTarget returns and clears a deferred approval scroll
// request only when it matches sessionID (or has empty SessionID).
func (s *ChatState) ConsumePendingApprovalTarget(sessionID string) (ApprovalScrollRequest, bool) {
	if s == nil || sessionID == "" {
		return ApprovalScrollRequest{}, false
	}
	s.approvalScrollMu.Lock()
	defer s.approvalScrollMu.Unlock()
	if s.pendingApproval == nil {
		return ApprovalScrollRequest{}, false
	}
	if s.pendingApproval.SessionID != "" && s.pendingApproval.SessionID != sessionID {
		return ApprovalScrollRequest{}, false
	}
	req := *s.pendingApproval
	s.pendingApproval = nil
	return req, true
}

// ConsumePendingScrollApproval reports whether a deferred jump-to-approval
// request is waiting for the current session and clears it when satisfied.
func (s *ChatState) ConsumePendingScrollApproval() bool {
	_, ok := s.ConsumePendingApprovalTarget(s.SessionID.Peek())
	return ok
}

// ResolveApproval disables the approval buttons immediately on the UI thread
// and submits the user's decision on a background goroutine.
func (s *ChatState) ResolveApproval(approvalID string, dec agent.ApprovalDecision) {
	if s.disposed.Load() || approvalID == "" {
		return
	}
	s.bufMu.Lock()
	if s.runner != nil && (s.sessionGen != s.displayedGen || s.activeSessionID != s.displayedSessionID) {
		s.bufMu.Unlock()
		return
	}
	sid := s.displayedSessionID
	gen := s.displayedGen
	s.bufMu.Unlock()
	if sid == "" || s.runner == nil {
		return
	}

	row := s.findApprovalRow(approvalID)
	if row != nil {
		ap := row.Approval.Peek()
		if ap.Submitting || ap.Status != timeline.ApprovalPending {
			return
		}
		ap.Submitting = true
		ap.ErrorMsg = ""
		row.Approval.Set(ap)
	}

	go func() {
		err := s.runner.ResolveApproval(sid, approvalID, dec)
		if err != nil && !errors.Is(err, runner.ErrApprovalNotFound) {
			errText := err.Error()
			s.postUI(gen, func() {
				if r := s.findApprovalRow(approvalID); r != nil {
					ap := r.Approval.Peek()
					if ap.Status == timeline.ApprovalPending {
						ap.Submitting = false
						ap.ErrorMsg = "审批提交失败：" + errText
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

func (s *ChatState) syncPinned(expectedGen uint64, targetID string) {
	if s.runner == nil {
		return
	}
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	s.bufMu.Lock()
	valid := !s.disposed.Load() && s.sessionGen == expectedGen && s.activeSessionID == targetID
	s.bufMu.Unlock()
	if !valid {
		return
	}
	s.runner.PinSession(s.ownerID, targetID)
	s.pinnedSessionID = targetID
}

func (s *ChatState) clearPinnedIfMatches(targetID string) {
	if s.runner == nil || targetID == "" {
		return
	}
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	if s.pinnedSessionID != targetID {
		return
	}
	s.bufMu.Lock()
	stillActive := s.activeSessionID == targetID
	s.bufMu.Unlock()
	if stillActive {
		return
	}
	s.runner.UnpinOwner(s.ownerID)
	s.pinnedSessionID = ""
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

func (s *ChatState) postOpenUI(openGen uint64, fn func()) {
	if s.disposed.Load() || fn == nil {
		return
	}
	s.bufMu.Lock()
	c := s.ctx
	if s.disposed.Load() || s.openGen != openGen || c == nil {
		s.bufMu.Unlock()
		return
	}
	s.bufMu.Unlock()

	c.Post(func() {
		if s.disposed.Load() {
			return
		}
		s.bufMu.Lock()
		valid := s.openGen == openGen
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

func (s *ChatState) isOpenStale(openGen uint64) bool {
	if s.disposed.Load() {
		return true
	}
	s.bufMu.Lock()
	stale := s.openGen != openGen
	s.bufMu.Unlock()
	return stale
}

// mergeEventLocked folds ev into the pending buffer while s.bufMu is held.
// It returns true if the event requires an immediate UI flush.
func (s *ChatState) mergeEventLocked(ev runner.SessionEvent) bool {
	if ev.Kind == runner.SessionEventDeleted {
		s.pendingDeleted = true
		s.pendingReset = nil
		s.pendingResetPatch = nil
		s.pendingTreeUpdate = nil
		s.pendingOrder = nil
		clear(s.pendingItems)
		s.hasUsage = false
		s.hasQueue = false
		s.hasStatus = false
		s.hasConflict = false
		s.latestConflict = ""
		return true
	}
	// Ignore any late events once deletion is queued for this binding.
	if s.pendingDeleted {
		return false
	}

	switch ev.Kind {
	case runner.SessionEventReloaded:
		if ev.Snapshot == nil {
			return false
		}
		evEpoch := ev.Epoch
		if evEpoch == 0 {
			evEpoch = ev.Snapshot.Epoch
		}
		if evEpoch != 0 {
			if evEpoch < s.baselineEpoch {
				return false
			}
			if evEpoch == s.baselineEpoch {
				if ev.Seq != 0 && ev.Seq <= s.baselineSeq {
					return false
				}
				if ev.Seq == 0 && ev.Snapshot.Seq <= s.baselineSeq {
					return false
				}
			}
		}
		s.reloadedCount++
		if evEpoch != 0 {
			s.baselineEpoch = evEpoch
		}
		s.baselineSeq = ev.Snapshot.Seq
		s.pendingReset = ev.Snapshot
		s.pendingResetPatch = nil
		s.pendingTreeUpdate = nil
		s.pendingOrder = nil
		clear(s.pendingItems)
		s.hasUsage = false
		s.hasQueue = false
		s.hasStatus = false
		s.hasConflict = !ev.Snapshot.Status.HasConflict
		s.latestConflict = ""
		s.pendingDeleted = false
		return true
	}

	// Ignore stale events from superseded handle epochs or already covered by baseline.
	if ev.Epoch != 0 && ev.Epoch < s.baselineEpoch {
		return false
	}
	if ev.Seq != 0 && ev.Seq <= s.baselineSeq && (ev.Epoch == 0 || ev.Epoch == s.baselineEpoch) {
		return false
	}

	switch ev.Kind {
	case runner.SessionEventTreeUpdated:
		if ev.Tree != nil {
			if s.pendingTreeUpdate == nil {
				cp := *ev.Tree
				cp.Tree = timeline.CloneTreeSnapshot(ev.Tree.Tree)
				if len(ev.Tree.EntryByID) > 0 {
					cp.EntryByID = make(map[string]timeline.EntryBinding, len(ev.Tree.EntryByID))
					for k, v := range ev.Tree.EntryByID {
						cp.EntryByID[k] = v
					}
				}
				s.pendingTreeUpdate = &cp
			} else {
				s.pendingTreeUpdate.LeafID = ev.Tree.LeafID
				s.pendingTreeUpdate.Tree = timeline.CloneTreeSnapshot(ev.Tree.Tree)
				if len(ev.Tree.EntryByID) > 0 {
					if s.pendingTreeUpdate.EntryByID == nil {
						s.pendingTreeUpdate.EntryByID = make(map[string]timeline.EntryBinding, len(ev.Tree.EntryByID))
					}
					for k, v := range ev.Tree.EntryByID {
						s.pendingTreeUpdate.EntryByID[k] = v
					}
				}
			}
			return true
		}
	case runner.SessionEventConflict:
		s.hasConflict = true
		s.latestConflict = ev.Message
		return true
	case runner.SessionEventStatus:
		if ev.Status != nil {
			s.hasStatus = true
			s.latestStatus = *ev.Status
			return ev.Status.State != runner.StateRunning || ev.Status.HasConflict
		}
	case runner.SessionEventPatch:
		if ev.Patch != nil {
			s.hasUsage = true
			s.latestUsage = ev.Patch.Usage
			s.hasQueue = true
			s.latestQueue = ev.Patch.Queue
			if ev.Patch.Op == timeline.OpReset {
				s.pendingResetPatch = ev.Patch
				s.pendingTreeUpdate = nil
				s.pendingOrder = nil
				clear(s.pendingItems)
				return true
			}
			if ev.Patch.Item != nil {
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
				return isImmediateItem(it)
			}
		}
	}
	return false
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

	immediate := s.mergeEventLocked(ev)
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
		after := s.afterFunc
		s.flushTimer = after(interval, func() {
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
		deletedSID:  s.activeSessionID,
		resetSnap:   s.pendingReset,
		resetPatch:  s.pendingResetPatch,
		order:       s.pendingOrder,
		items:       s.pendingItems,
		treeUpdate:  s.pendingTreeUpdate,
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
	s.pendingTreeUpdate = nil
	s.pendingOrder = nil
	s.pendingItems = make(map[string]pendingItemOp)
	s.hasUsage = false
	s.hasQueue = false
	s.hasStatus = false
	s.hasConflict = false
	s.latestConflict = ""
	var deletedUnsub func()
	if batch.deleted {
		s.sessionGen++
		s.activeSessionID = ""
		s.displayedSessionID = ""
		s.displayedGen = s.sessionGen
		s.baselineEpoch = 0
		s.baselineSeq = 0
		deletedUnsub = s.unsub
		s.unsub = nil
	}
	s.bufMu.Unlock()

	if batch.deleted {
		if deletedUnsub != nil {
			deletedUnsub()
		}
		s.clearSessionUI()
		s.clearPinnedIfMatches(batch.deletedSID)
		if s.opts.OnSessionDeleted != nil {
			s.opts.OnSessionDeleted(batch.deletedSID)
		}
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
		if batch.status.Provider != "" {
			s.Provider.Set(batch.status.Provider)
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
		if s.opts.OnStatusSynced != nil && batch.status.SessionID != "" && s.displayedSessionID == batch.status.SessionID {
			s.opts.OnStatusSynced(batch.status)
		}
	}
	if batch.hasConflict {
		s.ConflictMsg.Set(batch.conflict)
	}
	if batch.treeUpdate != nil {
		s.applyTreeUpdateUI(batch.treeUpdate)
	}
}

func (s *ChatState) clearSessionUI() {
	s.SessionID.Set("")
	s.Title.Set("")
	s.CwdInfo = nil
	s.Cwd.Set("")
	s.Model.Set("")
	s.Provider.Set("")
	s.Thinking.Set("")
	s.Status.Set(runner.SessionStatus{State: runner.StateIdle})
	s.Usage.Set(timeline.UsageSnapshot{})
	s.Queue.Set(timeline.QueueState{})
	s.ConflictMsg.Set("")
	s.CurrentLeafID.Set("")
	s.Tree.Set(timeline.TreeSnapshot{})
	s.BranchSwitching.Set(false)
	s.ClearPendingApprovalTarget()
	s.submittingEdit = false
	if s.EditingBranch.Peek() != nil {
		s.EditingBranch.Set(nil)
		if s.opts.OnCancelBranchEdit != nil {
			s.opts.OnCancelBranchEdit(false)
		}
	}
	clear(s.rowIndex)
	s.Items.Set(nil)
}

func (s *ChatState) applySnapshotUI(gen uint64, snap *runner.SessionSnapshot) {
	prevSID := s.SessionID.Peek()
	prevLeaf := s.CurrentLeafID.Peek()
	if s.beforeSnapFn != nil && prevSID != "" && (prevSID != snap.SessionID || prevLeaf != snap.LeafID) {
		s.beforeSnapFn(prevSID, prevLeaf)
	}
	isSameSession := prevSID == snap.SessionID
	s.bufMu.Lock()
	snapOpenGen := uint64(0)
	if s.sessionGen == gen {
		s.displayedSessionID = snap.SessionID
		s.displayedGen = gen
		snapOpenGen = s.sessionOpenGen
	}
	s.bufMu.Unlock()

	s.SessionID.Set(snap.SessionID)
	s.Title.Set(snap.Title)
	s.CwdInfo = snap.CwdInfo
	s.Cwd.Set(snap.Cwd)
	s.Model.Set(snap.Model)
	s.Provider.Set(snap.Provider)
	s.Thinking.Set(snap.ThinkingLevel)
	s.Status.Set(snap.Status)
	s.Usage.Set(snap.Timeline.Usage)
	s.Queue.Set(snap.Timeline.Queue)
	leafID := snap.LeafID
	if leafID == "" {
		leafID = snap.Timeline.LeafID
	}
	tree := snap.Tree
	if tree.CurrentLeafID == "" && len(tree.Nodes) == 0 && len(snap.Timeline.Tree.Nodes) > 0 {
		tree = snap.Timeline.Tree
	}
	s.CurrentLeafID.Set(leafID)
	s.Tree.Set(timeline.CloneTreeSnapshot(tree))
	s.BranchSwitching.Set(false)
	if !isSameSession {
		// Clear EditingBranch silently so OnSessionSynced -> Composer.OnSessionSwitching
		// can preserve the previous session's stashed original draft and attachments.
		s.submittingEdit = false
		s.EditingBranch.Set(nil)
	} else if s.EditingBranch.Peek() != nil && !s.submittingEdit {
		// User-initiated reload/branch switch cancels uncommitted edit and restores original draft.
		s.EditingBranch.Set(nil)
		if s.opts.OnCancelBranchEdit != nil {
			s.opts.OnCancelBranchEdit(true)
		}
	}
	if snap.Status.HasConflict {
		if s.ConflictMsg.Peek() == "" {
			s.ConflictMsg.Set("会话在外部被修改，请重新加载以同步最新内容。")
		}
	} else {
		s.ConflictMsg.Set("")
	}
	s.resetTimelineUI(gen, snap.Timeline.Items)
	s.syncBranchesUI(tree)
	s.emitPendingApprovalScrollUI(snap.SessionID, snapOpenGen)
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
		ID:            item.ID,
		Kind:          item.Kind,
		EntryID:       ui.NewSignal(item.EntryID),
		Branch:        ui.NewSignal[*timeline.BranchPoint](nil),
		ExtraBranches: ui.NewSignalFunc([]timeline.BranchPoint(nil), nil),
		Text:          ui.NewSignal(""),
		Done:          ui.NewSignal(true),
		Expanded:      ui.NewSignal(s.expandedCache[item.ID]),
		ShowFull:      ui.NewSignal(false),
		Meta:          ui.NewSignal(""),
		Notice:        ui.NewSignal(timeline.NoticeItem{}),
		Tool:          ui.NewSignal(ToolRowState{}),
		Approval:      ui.NewSignal(ApprovalRowState{}),
		Images:        ui.NewSignalFunc([]*DecodedImage(nil), nil),
	}
	s.populateRow(gen, row, item, false)
	return row
}

func (s *ChatState) updateRow(gen uint64, row *TimelineRow, item timeline.Item) {
	s.populateRow(gen, row, item, true)
}

func (s *ChatState) populateRow(gen uint64, row *TimelineRow, item timeline.Item, isUpdate bool) {
	if item.EntryID != "" && row.EntryID.Peek() != item.EntryID {
		row.EntryID.Set(item.EntryID)
	}
	switch item.Kind {
	case timeline.ItemUser:
		if item.User == nil {
			return
		}
		row.terminalParts = item.User.TerminalParts
		row.referenceHint = item.User.ReferenceHint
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
		reviewPath, reason := tc.ReviewPath(s.Cwd.Peek())
		row.Tool.Set(ToolRowState{
			ReviewPath: reviewPath, ReviewReason: reason, ReviewSession: s.SessionID.Peek(), ReviewDir: s.Cwd.Peek(),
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
		errMsg := ""
		if isUpdate && ap.Status == timeline.ApprovalPending {
			prev := row.Approval.Peek()
			submitting = prev.Submitting
			errMsg = prev.ErrorMsg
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
			ErrorMsg:   errMsg,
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
		s.pendingTreeUpdate != nil ||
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
	s.pendingTreeUpdate = nil
	s.pendingOrder = nil
	clear(s.pendingItems)
	s.hasUsage = false
	s.hasQueue = false
	s.hasStatus = false
	s.hasConflict = false
	s.latestConflict = ""
}
