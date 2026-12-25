package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

type sessionSubscriber struct {
	id uint64
	fn func(SessionEvent)
}

type globalSubscriber struct {
	id uint64
	fn func(GlobalEvent)
}

// SessionManager orchestrates multiple concurrent agent sessions across projects,
// mediating lifecycle, event reduction, approvals, conflict checks, and idle reaping.
type SessionManager struct {
	store            session.Store
	configStore      *config.Store
	catalog          *config.Catalog
	trustMgr         *trust.Manager
	idleTTL          time.Duration
	reapInterval     time.Duration
	clock            func() time.Time
	newHandleFunc    func(opts ...agent.Option) (sessionHandle, error)
	resumeHandleFunc func(ctx context.Context, store session.Store, id string, opts ...agent.Option) (sessionHandle, error)

	baseCtx    context.Context
	baseCancel context.CancelFunc
	stopCh     chan struct{}
	reaperWG   sync.WaitGroup
	bgWG       sync.WaitGroup
	closeOnce  sync.Once

	// Lock ordering rule: m.mu MUST always be acquired before ms.mu.
	// Neither lock may be held while calling store I/O, agent.Session blocking
	// methods, or subscriber callbacks.
	mu              sync.RWMutex
	closed          bool
	pinnedSessionID string
	sessions        map[string]*managedSession
	nextSubID       uint64
	subs            map[string][]sessionSubscriber
	globalSubs      []globalSubscriber
}

type managedSession struct {
	mgr    *SessionManager
	id     string
	sess   sessionHandle
	broker *approvalBroker
	unsub  func()

	mu            sync.Mutex
	closed        bool
	title         string
	cwd           string
	model         string
	provider      string
	thinkingLevel string
	state         RunState
	runInFlight   bool
	opInFlight    bool
	settledSeen   bool
	hasConflict   bool
	hasSentMsg    bool
	lastError     string
	lastActiveAt  time.Time
	stamp         storeStamp
	preRunStamp   storeStamp
	runCancel     context.CancelFunc
	runDone       chan struct{}
	reducer       *timeline.Reducer
}

// NewManager creates and starts a SessionManager. opts.SessionStore must be non-nil.
func NewManager(opts Options) (*SessionManager, error) {
	if opts.SessionStore == nil {
		return nil, fmt.Errorf("runner: SessionStore must not be nil")
	}
	idleTTL := opts.IdleTTL
	if idleTTL <= 0 {
		idleTTL = DefaultIdleTTL
	}
	reapInterval := opts.ReapInterval
	if reapInterval <= 0 {
		reapInterval = DefaultReapInterval
	}
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}

	newHandle := func(aOpts ...agent.Option) (sessionHandle, error) {
		if opts.NewSessionFunc != nil {
			return opts.NewSessionFunc(aOpts...)
		}
		return agent.New(aOpts...)
	}
	resumeHandle := func(ctx context.Context, store session.Store, id string, aOpts ...agent.Option) (sessionHandle, error) {
		if opts.ResumeSessionFunc != nil {
			return opts.ResumeSessionFunc(ctx, store, id, aOpts...)
		}
		return agent.Resume(ctx, store, id, aOpts...)
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	m := &SessionManager{
		store:            opts.SessionStore,
		configStore:      opts.ConfigStore,
		catalog:          opts.Catalog,
		trustMgr:         opts.TrustManager,
		idleTTL:          idleTTL,
		reapInterval:     reapInterval,
		clock:            clock,
		newHandleFunc:    newHandle,
		resumeHandleFunc: resumeHandle,
		baseCtx:          baseCtx,
		baseCancel:       baseCancel,
		stopCh:           make(chan struct{}),
		sessions:         make(map[string]*managedSession),
		subs:             make(map[string][]sessionSubscriber),
	}

	m.reaperWG.Add(1)
	go m.reaperLoop()
	return m, nil
}

// SetPinnedSession marks sessionID as immune to idle TTL reaping. Pass "" to unpin.
func (m *SessionManager) SetPinnedSession(sessionID string) {
	m.mu.Lock()
	m.pinnedSessionID = sessionID
	m.mu.Unlock()
}

// CreateSession validates opts.Cwd, creates a new persisted agent session,
// attaches event/approval plumbing, and returns its initial SessionSnapshot.
func (m *SessionManager) CreateSession(ctx context.Context, opts CreateOptions) (*SessionSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.isClosed() {
		return nil, agent.ErrSessionClosed
	}
	if err := projects.CheckCwd("", opts.Cwd); err != nil {
		return nil, err
	}
	cleanedCwd := filepath.Clean(strings.TrimSpace(opts.Cwd))

	aOpts := m.buildAgentOptions()
	aOpts = append(aOpts, agent.WithWorkingDir(cleanedCwd))
	if model := strings.TrimSpace(opts.Model); model != "" {
		aOpts = append(aOpts, agent.WithModel(model))
	}
	if thinking := strings.TrimSpace(opts.ThinkingLevel); thinking != "" {
		aOpts = append(aOpts, agent.WithThinkingLevel(thinking))
	}

	var ms *managedSession
	broker := newApprovalBroker(func(pendingCount int) {
		if ms != nil {
			ms.onPendingApprovalChange(pendingCount)
		}
	})
	aOpts = append(aOpts, agent.WithApprovalHandler(broker.Handler))

	sess, err := m.newHandleFunc(aOpts...)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(opts.Title)
	if title != "" {
		if err := session.UpdateTitle(m.store, sess.ID(), title); err != nil {
			_ = sess.Close()
			return nil, err
		}
	}

	stamp, err := readStoreStamp(m.store, sess.ID(), sess.LeafID())
	if err != nil {
		_ = sess.Close()
		return nil, err
	}

	now := m.clock()
	reducer := timeline.NewReducer(m.clock)
	initSnap := timeline.Snapshot{}
	if win := m.lookupContextWindow(sess.Provider(), sess.Model()); win > 0 {
		timeline.ApplyContextWindow(&initSnap.Usage, win)
	}
	reducer.Reset(initSnap)

	ms = &managedSession{
		mgr:           m,
		id:            sess.ID(),
		sess:          sess,
		broker:        broker,
		title:         title,
		cwd:           sess.WorkingDir(),
		model:         sess.Model(),
		provider:      sess.Provider(),
		thinkingLevel: sess.ThinkingLevel(),
		state:         StateIdle,
		lastActiveAt:  now,
		stamp:         stamp,
		reducer:       reducer,
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = sess.Close()
		return nil, agent.ErrSessionClosed
	}
	m.sessions[ms.id] = ms
	m.mu.Unlock()

	ms.unsub = sess.Subscribe(ms.handleAgentEvent)
	snap := ms.snapshot()
	st := snap.Status
	m.emitGlobal(GlobalEvent{SessionID: ms.id, Status: &st, ListDirty: true})
	return snap, nil
}

// OpenSession returns the snapshot of an already-open session or resumes it from
// session.Store and replays its history into a timeline.Snapshot.
func (m *SessionManager) OpenSession(ctx context.Context, sessionID string, opts OpenOptions) (*SessionSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.isClosed() {
		return nil, agent.ErrSessionClosed
	}

	if existing := m.getSession(sessionID); existing != nil {
		existing.touch(m.clock())
		return existing.snapshot(), nil
	}

	ms, snap, err := m.loadSession(ctx, sessionID, opts)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		ms.closeHandle()
		return nil, agent.ErrSessionClosed
	}
	if winner, exists := m.sessions[sessionID]; exists {
		m.mu.Unlock()
		ms.closeHandle()
		winner.touch(m.clock())
		return winner.snapshot(), nil
	}
	m.sessions[sessionID] = ms
	m.mu.Unlock()

	ms.unsub = ms.sess.Subscribe(ms.handleAgentEvent)
	st := snap.Status
	m.emitGlobal(GlobalEvent{SessionID: sessionID, Status: &st})
	return snap, nil
}

func (m *SessionManager) loadSession(ctx context.Context, sessionID string, opts OpenOptions) (*managedSession, *SessionSnapshot, error) {
	tr, err := m.store.Get(sessionID)
	if err != nil {
		return nil, nil, err
	}
	res, err := m.store.ResolveBranch(sessionID, "")
	if err != nil {
		return nil, nil, err
	}
	replayed, err := timeline.FromTranscript(tr, res)
	if err != nil {
		return nil, nil, err
	}

	aOpts := m.buildAgentOptions()
	aOpts = append(aOpts, agent.WithMissingCwdPolicy(opts.MissingCwdPolicy))
	if fb := strings.TrimSpace(opts.FallbackCwd); fb != "" {
		aOpts = append(aOpts, agent.WithWorkingDir(filepath.Clean(fb)))
	}

	var ms *managedSession
	broker := newApprovalBroker(func(pendingCount int) {
		if ms != nil {
			ms.onPendingApprovalChange(pendingCount)
		}
	})
	aOpts = append(aOpts, agent.WithApprovalHandler(broker.Handler))

	sess, err := m.resumeHandleFunc(ctx, m.store, sessionID, aOpts...)
	if err != nil {
		return nil, nil, err
	}

	if win := m.lookupContextWindow(sess.Provider(), sess.Model()); win > 0 {
		timeline.ApplyContextWindow(&replayed.Usage, win)
	}

	stamp := stampFromTranscript(tr, sess.LeafID())
	reducer := timeline.NewReducer(m.clock)
	reducer.Reset(replayed)

	hasUserMsg := false
	for _, it := range replayed.Items {
		if it.Kind == timeline.ItemUser {
			hasUserMsg = true
			break
		}
	}

	cwd := sess.WorkingDir()
	if cwd == "" {
		cwd = tr.Header.Cwd
	}
	title := tr.Header.Title

	ms = &managedSession{
		mgr:           m,
		id:            sessionID,
		sess:          sess,
		broker:        broker,
		title:         title,
		cwd:           cwd,
		model:         sess.Model(),
		provider:      sess.Provider(),
		thinkingLevel: sess.ThinkingLevel(),
		state:         StateIdle,
		hasSentMsg:    hasUserMsg,
		lastActiveAt:  m.clock(),
		stamp:         stamp,
		reducer:       reducer,
	}
	return ms, ms.snapshot(), nil
}

// Snapshot returns a read-only snapshot for an already-open session without
// performing any disk I/O. If the session is not loaded, ErrSessionNotOpen is returned.
func (m *SessionManager) Snapshot(sessionID string) (*SessionSnapshot, error) {
	ms := m.getSession(sessionID)
	if ms == nil {
		return nil, ErrSessionNotOpen
	}
	return ms.snapshot(), nil
}

// Send validates state, checks for external disk modifications, scales attached
// images, appends the user item immediately, and starts streaming the agent run
// in a background goroutine.
func (m *SessionManager) Send(ctx context.Context, sessionID string, req SendRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 {
		return fmt.Errorf("runner: message text or images must not be empty")
	}

	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return agent.ErrSessionClosed
	}
	if ms.state != StateIdle || ms.runInFlight || ms.opInFlight {
		ms.mu.Unlock()
		return agent.ErrSessionBusy
	}
	if ms.hasConflict {
		ms.mu.Unlock()
		return ErrExternalConflict
	}
	ms.runInFlight = true
	baseStamp := ms.stamp
	provider := ms.provider
	model := ms.model
	ms.mu.Unlock()

	sessLeaf := ms.sess.LeafID()

	releaseBusy := func() {
		ms.mu.Lock()
		ms.runInFlight = false
		ms.mu.Unlock()
	}

	// Optimistic concurrency check before sending.
	currentStamp, err := readStoreStamp(m.store, sessionID, sessLeaf)
	if err != nil {
		releaseBusy()
		return err
	}
	if conflictsBeforeSend(baseStamp, currentStamp) {
		ms.mu.Lock()
		ms.hasConflict = true
		ms.runInFlight = false
		st := ms.statusLocked()
		ms.mu.Unlock()

		m.emitSession(SessionEvent{
			SessionID: sessionID,
			Kind:      SessionEventConflict,
			Message:   externalConflictMessage,
		})
		m.emitSession(SessionEvent{
			SessionID: sessionID,
			Kind:      SessionEventStatus,
			Status:    &st,
		})
		m.emitGlobal(GlobalEvent{
			SessionID: sessionID,
			Status:    &st,
			ListDirty: true,
		})
		return ErrExternalConflict
	}

	parts, imgRefs, err := m.prepareContentParts(provider, model, req)
	if err != nil {
		releaseBusy()
		return err
	}

	runCtx, runCancel := context.WithCancel(m.baseCtx)
	runDone := make(chan struct{})

	ms.mu.Lock()
	if ms.closed {
		ms.runInFlight = false
		ms.mu.Unlock()
		runCancel()
		close(runDone)
		return agent.ErrSessionClosed
	}
	ms.state = StateRunning
	ms.lastActiveAt = m.clock()
	ms.lastError = ""
	ms.preRunStamp = currentStamp
	ms.settledSeen = false
	ms.runCancel = runCancel
	ms.runDone = runDone

	userPatch := ms.reducer.AppendUserMessage(req.Text, imgRefs, "")
	var autoTitle string
	if !ms.hasSentMsg && ms.title == "" {
		if trimmed := strings.TrimSpace(req.Text); trimmed != "" {
			autoTitle = truncateTitle(trimmed, 80)
			ms.title = autoTitle
		}
	}
	ms.hasSentMsg = true
	st := ms.statusLocked()
	ms.mu.Unlock()

	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventPatch, Patch: &userPatch})
	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st})
	m.emitGlobal(GlobalEvent{SessionID: sessionID, Status: &st})

	if autoTitle != "" {
		m.bgWG.Add(1)
		go func(id, title string) {
			defer m.bgWG.Done()
			if err := session.UpdateTitle(m.store, id, title); err == nil {
				m.emitGlobal(GlobalEvent{SessionID: id, ListDirty: true})
			}
		}(sessionID, autoTitle)
	}

	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		defer close(runDone)
		defer runCancel()

		_, runErr := ms.sess.StreamContent(runCtx, parts, nil)
		ms.finishRun(runErr)
	}()

	return nil
}

func (ms *managedSession) finishRun(runErr error) {
	ms.mu.Lock()
	var fallbackPatches []timeline.Patch
	if !ms.settledSeen {
		reason := "completed"
		errMsg := ""
		if runErr != nil {
			if errors.Is(runErr, context.Canceled) {
				reason = "aborted"
			} else {
				reason = "error"
				errMsg = runErr.Error()
				ms.lastError = errMsg
			}
		}
		fallbackPatches = ms.reducer.Apply(agent.AgentSettledEvent{
			Reason: reason,
			Error:  errMsg,
		})
	}
	preRun := ms.preRunStamp
	ms.mu.Unlock()

	sessLeaf := ms.sess.LeafID()

	for i := range fallbackPatches {
		p := fallbackPatches[i]
		ms.mgr.emitSession(SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: &p})
	}

	// Post-run optimistic conflict check.
	postStamp, stampErr := readStoreStamp(ms.mgr.store, ms.id, sessLeaf)
	var conflictPatch *timeline.Patch
	detectedConflict := false

	ms.mu.Lock()
	if stampErr == nil {
		ms.stamp = postStamp
		if conflictsAfterRun(preRun, sessLeaf, postStamp) && !ms.hasConflict {
			ms.hasConflict = true
			detectedConflict = true
			p := ms.reducer.AppendNotice(timeline.NoticeWarning, timeline.NoticeConflict, "检测到外部修改冲突", externalConflictMessage)
			conflictPatch = &p
		}
	}
	ms.state = StateIdle
	ms.runInFlight = false
	ms.runCancel = nil
	ms.runDone = nil
	ms.lastActiveAt = ms.mgr.clock()
	st := ms.statusLocked()
	ms.mu.Unlock()

	if conflictPatch != nil {
		ms.mgr.emitSession(SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: conflictPatch})
	}
	if detectedConflict {
		ms.mgr.emitSession(SessionEvent{
			SessionID: ms.id,
			Kind:      SessionEventConflict,
			Message:   externalConflictMessage,
		})
	}
	ms.mgr.emitSession(SessionEvent{SessionID: ms.id, Kind: SessionEventStatus, Status: &st})
	ms.mgr.emitGlobal(GlobalEvent{SessionID: ms.id, Status: &st, ListDirty: detectedConflict})
}

// Steer enqueues a steering message into an active run.
func (m *SessionManager) Steer(ctx context.Context, sessionID string, req SendRequest) error {
	return m.enqueue(ctx, sessionID, req, true)
}

// FollowUp enqueues a follow-up message to execute after the active run settles.
func (m *SessionManager) FollowUp(ctx context.Context, sessionID string, req SendRequest) error {
	return m.enqueue(ctx, sessionID, req, false)
}

func (m *SessionManager) enqueue(ctx context.Context, sessionID string, req SendRequest, isSteer bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 {
		return fmt.Errorf("runner: message text or images must not be empty")
	}

	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return agent.ErrSessionClosed
	}
	if ms.state == StateCompacting {
		ms.mu.Unlock()
		return agent.ErrSessionBusy
	}
	if ms.state == StateIdle || !ms.runInFlight {
		ms.mu.Unlock()
		return agent.ErrSessionIdle
	}
	provider := ms.provider
	model := ms.model
	ms.mu.Unlock()

	parts, imgRefs, err := m.prepareContentParts(provider, model, req)
	if err != nil {
		return err
	}

	if isSteer {
		err = ms.sess.SteerContent(ctx, parts)
	} else {
		err = ms.sess.FollowUpContent(ctx, parts)
	}
	if err != nil {
		return err
	}

	kind := "follow_up"
	if isSteer {
		kind = "steer"
	}
	ms.mu.Lock()
	ms.lastActiveAt = m.clock()
	patch := ms.reducer.AppendUserMessage(req.Text, imgRefs, kind)
	ms.mu.Unlock()

	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventPatch, Patch: &patch})
	return nil
}

// Abort cancels the active run and any pending approvals for sessionID.
func (m *SessionManager) Abort(sessionID string) error {
	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}
	ms.sess.Abort()
	ms.broker.CancelAll()
	return nil
}

// ResolveApproval delivers a decision for approvalID idempotently.
func (m *SessionManager) ResolveApproval(sessionID, approvalID string, dec agent.ApprovalDecision) error {
	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}
	return ms.broker.Resolve(approvalID, dec)
}

// SetModel switches the active model for an idle session and refreshes the
// store baseline so subsequent sends do not raise false conflict warnings.
func (m *SessionManager) SetModel(ctx context.Context, sessionID, model string, opts ...agent.SetModelOption) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}
	if err := ms.beginIdleOp(false); err != nil {
		return err
	}

	err := ms.sess.SetModel(model, opts...)
	var stamp storeStamp
	var stampErr error
	if err == nil {
		stamp, stampErr = readStoreStamp(m.store, sessionID, ms.sess.LeafID())
	}

	ms.mu.Lock()
	ms.opInFlight = false
	if err == nil {
		ms.model = ms.sess.Model()
		ms.provider = ms.sess.Provider()
		ms.thinkingLevel = ms.sess.ThinkingLevel()
		if stampErr == nil {
			ms.stamp = stamp
		}
		ms.lastActiveAt = m.clock()
	}
	st := ms.statusLocked()
	ms.mu.Unlock()

	if err == nil {
		m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st})
		m.emitGlobal(GlobalEvent{SessionID: sessionID, Status: &st})
	}
	return err
}

// SetThinkingLevel updates the reasoning effort level for an idle session.
func (m *SessionManager) SetThinkingLevel(ctx context.Context, sessionID, level string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}
	if err := ms.beginIdleOp(false); err != nil {
		return err
	}

	err := ms.sess.SetThinkingLevel(level)
	var stamp storeStamp
	var stampErr error
	if err == nil {
		stamp, stampErr = readStoreStamp(m.store, sessionID, ms.sess.LeafID())
	}

	ms.mu.Lock()
	ms.opInFlight = false
	if err == nil {
		ms.thinkingLevel = ms.sess.ThinkingLevel()
		if stampErr == nil {
			ms.stamp = stamp
		}
		ms.lastActiveAt = m.clock()
	}
	st := ms.statusLocked()
	ms.mu.Unlock()

	if err == nil {
		m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st})
		m.emitGlobal(GlobalEvent{SessionID: sessionID, Status: &st})
	}
	return err
}

// Compact manually compacts context on an idle session.
func (m *SessionManager) Compact(ctx context.Context, sessionID, instructions string) (*agent.CompactionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ms := m.getSession(sessionID)
	if ms == nil {
		return nil, ErrSessionNotOpen
	}
	if err := ms.beginIdleOp(true); err != nil {
		return nil, err
	}

	ms.mu.Lock()
	startSt := ms.statusLocked()
	ms.mu.Unlock()
	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &startSt})
	m.emitGlobal(GlobalEvent{SessionID: sessionID, Status: &startSt})

	var cOpts []agent.CompactOption
	if strings.TrimSpace(instructions) != "" {
		cOpts = append(cOpts, agent.WithCompactInstructions(instructions))
	}
	res, err := ms.sess.Compact(ctx, cOpts...)
	stamp, stampErr := readStoreStamp(m.store, sessionID, ms.sess.LeafID())

	ms.mu.Lock()
	ms.opInFlight = false
	ms.state = StateIdle
	if stampErr == nil {
		ms.stamp = stamp
	}
	ms.lastActiveAt = m.clock()
	endSt := ms.statusLocked()
	ms.mu.Unlock()

	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &endSt})
	m.emitGlobal(GlobalEvent{SessionID: sessionID, Status: &endSt})
	return res, err
}

// ReloadSession closes the existing in-memory handle (if idle), clears any
// conflict flag, replays fresh state from session.Store, and broadcasts SessionEventReloaded.
func (m *SessionManager) ReloadSession(ctx context.Context, sessionID string) (*SessionSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.isClosed() {
		return nil, agent.ErrSessionClosed
	}

	m.mu.Lock()
	old, exists := m.sessions[sessionID]
	if exists {
		old.mu.Lock()
		if old.state != StateIdle || old.runInFlight || old.opInFlight {
			old.mu.Unlock()
			m.mu.Unlock()
			return nil, agent.ErrSessionBusy
		}
		old.closed = true
		delete(m.sessions, sessionID)
		old.mu.Unlock()
	}
	m.mu.Unlock()

	if old != nil {
		old.closeHandle()
	}

	ms, snap, err := m.loadSession(ctx, sessionID, OpenOptions{})
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		ms.closeHandle()
		return nil, agent.ErrSessionClosed
	}
	if winner, ok := m.sessions[sessionID]; ok {
		m.mu.Unlock()
		ms.closeHandle()
		return winner.snapshot(), nil
	}
	m.sessions[sessionID] = ms
	m.mu.Unlock()

	ms.unsub = ms.sess.Subscribe(ms.handleAgentEvent)
	st := snap.Status
	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventReloaded, Snapshot: snap})
	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st})
	m.emitGlobal(GlobalEvent{SessionID: sessionID, Status: &st, ListDirty: true})
	return snap, nil
}

// DeleteSession closes an idle session handle (if loaded) and deletes it from
// session.Store. Returns agent.ErrSessionBusy if a run or compaction is active.
func (m *SessionManager) DeleteSession(ctx context.Context, sessionID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	old, exists := m.sessions[sessionID]
	if exists {
		old.mu.Lock()
		if old.state != StateIdle || old.runInFlight || old.opInFlight {
			old.mu.Unlock()
			m.mu.Unlock()
			return agent.ErrSessionBusy
		}
		old.closed = true
		delete(m.sessions, sessionID)
		old.mu.Unlock()
	}
	m.mu.Unlock()

	if old != nil {
		old.closeHandle()
	}

	if err := m.store.Delete(sessionID); err != nil {
		return err
	}

	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventDeleted})
	m.emitGlobal(GlobalEvent{SessionID: sessionID, ListDirty: true})
	return nil
}

// Subscribe registers fn for events belonging to sessionID. Call the returned
// function to unsubscribe idempotently.
func (m *SessionManager) Subscribe(sessionID string, fn func(SessionEvent)) func() {
	if fn == nil {
		return func() {}
	}
	m.mu.Lock()
	m.nextSubID++
	id := m.nextSubID
	m.subs[sessionID] = append(m.subs[sessionID], sessionSubscriber{id: id, fn: fn})
	m.mu.Unlock()

	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		list := m.subs[sessionID]
		for i, s := range list {
			if s.id == id {
				list = append(list[:i], list[i+1:]...)
				if len(list) == 0 {
					delete(m.subs, sessionID)
				} else {
					m.subs[sessionID] = list
				}
				return
			}
		}
	}
}

// SubscribeGlobal registers fn for status updates and list-dirty notifications
// across all managed sessions.
func (m *SessionManager) SubscribeGlobal(fn func(GlobalEvent)) func() {
	if fn == nil {
		return func() {}
	}
	m.mu.Lock()
	m.nextSubID++
	id := m.nextSubID
	m.globalSubs = append(m.globalSubs, globalSubscriber{id: id, fn: fn})
	m.mu.Unlock()

	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		for i, s := range m.globalSubs {
			if s.id == id {
				m.globalSubs = append(m.globalSubs[:i], m.globalSubs[i+1:]...)
				return
			}
		}
	}
}

// ActiveStatuses returns a snapshot copy of statuses for all currently loaded sessions.
func (m *SessionManager) ActiveStatuses() map[string]SessionStatus {
	m.mu.RLock()
	handles := make([]*managedSession, 0, len(m.sessions))
	for _, ms := range m.sessions {
		handles = append(handles, ms)
	}
	m.mu.RUnlock()

	out := make(map[string]SessionStatus, len(handles))
	for _, ms := range handles {
		ms.mu.Lock()
		out[ms.id] = ms.statusLocked()
		ms.mu.Unlock()
	}
	return out
}

// Close stops the idle reaper, aborts active runs and pending approvals, waits
// for background goroutines up to ctx.Done(), and closes every open session handle.
func (m *SessionManager) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var retErr error
	m.closeOnce.Do(func() {
		m.baseCancel()
		close(m.stopCh)

		m.mu.Lock()
		m.closed = true
		handles := make([]*managedSession, 0, len(m.sessions))
		for id, ms := range m.sessions {
			ms.mu.Lock()
			ms.closed = true
			handles = append(handles, ms)
			ms.mu.Unlock()
			delete(m.sessions, id)
		}
		m.mu.Unlock()

		for _, ms := range handles {
			ms.mu.Lock()
			cancel := ms.runCancel
			ms.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			ms.sess.Abort()
			ms.broker.CancelAll()
		}

		waitDone := make(chan struct{})
		go func() {
			m.reaperWG.Wait()
			m.bgWG.Wait()
			close(waitDone)
		}()

		select {
		case <-waitDone:
		case <-ctx.Done():
			retErr = ctx.Err()
		}

		for _, ms := range handles {
			if err := ms.closeHandle(); err != nil && retErr == nil {
				retErr = err
			}
		}
	})
	return retErr
}

func (ms *managedSession) handleAgentEvent(ev agent.Event) {
	if req, ok := ev.(agent.ApprovalRequiredEvent); ok {
		ms.broker.Prepare(req.ApprovalID)
	}

	ms.mu.Lock()
	patches := ms.reducer.Apply(ev)
	prevState := ms.state
	prevErr := ms.lastError
	statusChanged := false

	switch e := ev.(type) {
	case agent.ApprovalRequiredEvent:
		if ms.runInFlight && !ms.closed {
			ms.state = StateAwaitingApproval
		}
	case agent.ApprovalResolvedEvent:
		if ms.runInFlight && !ms.closed && ms.state == StateAwaitingApproval && ms.broker.PendingCount() == 0 {
			ms.state = StateRunning
		}
	case agent.ErrorEvent:
		if !e.Recoverable && e.Message != "" {
			ms.lastError = e.Message
		}
	case agent.AgentSettledEvent:
		ms.settledSeen = true
		if e.Reason == "error" && e.Error != "" {
			ms.lastError = e.Error
		}
	}

	if ms.state != prevState || ms.lastError != prevErr {
		statusChanged = true
	}
	if _, isApReq := ev.(agent.ApprovalRequiredEvent); isApReq {
		statusChanged = true
	}
	if _, isApRes := ev.(agent.ApprovalResolvedEvent); isApRes {
		statusChanged = true
	}

	var st SessionStatus
	if statusChanged {
		st = ms.statusLocked()
	}
	ms.mu.Unlock()

	for i := range patches {
		p := patches[i]
		ms.mgr.emitSession(SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: &p})
	}
	if statusChanged {
		ms.mgr.emitSession(SessionEvent{SessionID: ms.id, Kind: SessionEventStatus, Status: &st})
		ms.mgr.emitGlobal(GlobalEvent{SessionID: ms.id, Status: &st})
	}
}

func (ms *managedSession) onPendingApprovalChange(pendingCount int) {
	ms.mu.Lock()
	if ms.closed || !ms.runInFlight {
		ms.mu.Unlock()
		return
	}
	if pendingCount > 0 {
		ms.state = StateAwaitingApproval
	} else if ms.state == StateAwaitingApproval {
		ms.state = StateRunning
	}
	st := ms.statusLocked()
	ms.mu.Unlock()

	ms.mgr.emitSession(SessionEvent{SessionID: ms.id, Kind: SessionEventStatus, Status: &st})
	ms.mgr.emitGlobal(GlobalEvent{SessionID: ms.id, Status: &st})
}

func (ms *managedSession) beginIdleOp(compacting bool) error {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.closed {
		return agent.ErrSessionClosed
	}
	if ms.state != StateIdle || ms.runInFlight || ms.opInFlight {
		return agent.ErrSessionBusy
	}
	ms.opInFlight = true
	if compacting {
		ms.state = StateCompacting
	}
	return nil
}

func (ms *managedSession) touch(now time.Time) {
	ms.mu.Lock()
	ms.lastActiveAt = now
	ms.mu.Unlock()
}

func (ms *managedSession) statusLocked() SessionStatus {
	return SessionStatus{
		SessionID:        ms.id,
		State:            ms.state,
		PendingApprovals: ms.broker.PendingCount(),
		HasConflict:      ms.hasConflict,
		Model:            ms.model,
		ThinkingLevel:    ms.thinkingLevel,
		LastError:        ms.lastError,
	}
}

func (ms *managedSession) snapshot() *SessionSnapshot {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return &SessionSnapshot{
		SessionID:     ms.id,
		Title:         ms.title,
		Cwd:           ms.cwd,
		Model:         ms.model,
		Provider:      ms.provider,
		ThinkingLevel: ms.thinkingLevel,
		Status:        ms.statusLocked(),
		Timeline:      ms.reducer.Snapshot(),
	}
}

func (ms *managedSession) closeHandle() error {
	ms.mu.Lock()
	unsub := ms.unsub
	ms.unsub = nil
	ms.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	return ms.sess.Close()
}

func (m *SessionManager) getSession(sessionID string) *managedSession {
	m.mu.RLock()
	ms := m.sessions[sessionID]
	m.mu.RUnlock()
	return ms
}

func (m *SessionManager) isClosed() bool {
	m.mu.RLock()
	c := m.closed
	m.mu.RUnlock()
	return c
}

func (m *SessionManager) buildAgentOptions() []agent.Option {
	var opts []agent.Option
	opts = append(opts, agent.WithSessionStore(m.store), agent.WithSkills(), agent.WithMemory())

	var appCfg config.Config
	hasCfg := false
	if m.configStore != nil {
		if loaded, err := m.configStore.Load(); err == nil {
			appCfg = loaded.Config
			hasCfg = true
		}
	}
	if hasCfg || m.catalog != nil {
		opts = append(opts, agent.WithConfig(appCfg, m.catalog))
	}
	if m.trustMgr != nil {
		opts = append(opts, agent.WithTrustManager(m.trustMgr))
	}
	return opts
}

func (m *SessionManager) lookupImageLimits(provider, model string) config.ImageInputLimits {
	if m.catalog == nil {
		return config.ImageInputLimits{}
	}
	if entry, ok := m.catalog.Lookup(provider, model); ok && entry.ImageLimits != nil {
		return *entry.ImageLimits
	}
	return config.ImageInputLimits{}
}

func (m *SessionManager) lookupContextWindow(provider, model string) int {
	if m.catalog == nil {
		return 0
	}
	entry, ok := m.catalog.Lookup(provider, model)
	if !ok {
		return 0
	}
	win, err := entry.ContextWindow.ResolveContextWindow()
	if err != nil {
		return 0
	}
	return win
}

func (m *SessionManager) prepareContentParts(provider, model string, req SendRequest) ([]agent.ContentPart, []timeline.ImageRef, error) {
	limits := m.lookupImageLimits(provider, model)
	parts := make([]agent.ContentPart, 0, len(req.Images)+1)
	if req.Text != "" {
		parts = append(parts, agent.TextPart(req.Text))
	}
	var refs []timeline.ImageRef
	if len(req.Images) > 0 {
		refs = make([]timeline.ImageRef, 0, len(req.Images))
	}
	for _, img := range req.Images {
		scaled, mimeType, err := config.ScaleImage(img.Data, img.MIMEType, limits)
		if err != nil {
			return nil, nil, err
		}
		b64 := base64.StdEncoding.EncodeToString(scaled)
		parts = append(parts, agent.ImagePart(b64, mimeType))
		refs = append(refs, timeline.ImageRef{Data: b64, MIMEType: mimeType})
	}
	return parts, refs, nil
}

func (m *SessionManager) emitSession(ev SessionEvent) {
	m.mu.RLock()
	list := m.subs[ev.SessionID]
	var fns []func(SessionEvent)
	if len(list) > 0 {
		fns = make([]func(SessionEvent), len(list))
		for i, s := range list {
			fns[i] = s.fn
		}
	}
	m.mu.RUnlock()

	for _, fn := range fns {
		fn(ev)
	}
}

func (m *SessionManager) emitGlobal(ev GlobalEvent) {
	m.mu.RLock()
	var fns []func(GlobalEvent)
	if len(m.globalSubs) > 0 {
		fns = make([]func(GlobalEvent), len(m.globalSubs))
		for i, s := range m.globalSubs {
			fns[i] = s.fn
		}
	}
	m.mu.RUnlock()

	for _, fn := range fns {
		fn(ev)
	}
}

func truncateTitle(s string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(s), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}
