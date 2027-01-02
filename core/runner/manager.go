package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/compose"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/timeline"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type sessionSubscriber struct {
	id uint64
	fn func(SessionEvent)
}

type globalSubscriber struct {
	id uint64
	fn func(GlobalEvent)
}

type queuedEvent struct {
	session *SessionEvent
	global  *GlobalEvent
}

// SessionManager orchestrates multiple concurrent agent sessions across projects,
// mediating lifecycle, event reduction, approvals, conflict checks, and idle reaping.
type SessionManager struct {
	remindersPaused  atomic.Bool
	reminderGuard    func(context.Context, string, func()) bool
	reviewDir        string
	extensions       compose.Extensions
	store            session.Store
	configStore      *config.Store
	catalog          *config.Catalog
	creds            *config.CredentialManager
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
	catalogRev      uint64
	configRev       uint64
	pinnedByOwner   map[string]string
	sessions        map[string]*managedSession
	deleting        map[string]bool
	sessionGen      map[string]uint64
	nextSubID       uint64
	nextHandleEpoch uint64
	subs            map[string][]sessionSubscriber
	globalSubs      []globalSubscriber
}

var runSequence atomic.Uint64

type managedSession struct {
	reminders reminderState
	// Single-use authority held only by the original strict handle. Reload
	// creates a new managedSession. Any idle mutation or send consumes it.
	scheduledRoot   *workspace.Root
	liveEdits       map[string]string
	runID           uint64
	operationID     uint64
	aborted, failed bool
	mgr             *SessionManager
	id              string
	sess            sessionHandle
	broker          *approvalBroker

	mu            sync.Mutex
	unsub         func()
	closed        bool
	title         string
	cwd           string
	cwdInfo       os.FileInfo
	model         string
	modelAlias    string
	provider      string
	thinkingLevel string
	leafID        string
	explicitRoot  bool
	state         RunState
	configRev     uint64
	activeCredRef string
	forceRefresh  bool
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

	// Protected by mu. Drain pending SDK queue calls before ending the run.
	finishing      bool
	enqueuing      int
	enqueueDrained chan struct{}

	// Ordered per-session event queue ensuring Patch/Status/Global events are
	// delivered strictly in the order produced under ms.mu.
	epoch       uint64
	eventSeq    uint64
	dispatching bool
	eventQ      []queuedEvent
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
		reviewDir:        opts.ReviewDir,
		extensions:       opts.Extensions,
		store:            opts.SessionStore,
		configStore:      opts.ConfigStore,
		catalog:          opts.Catalog,
		creds:            opts.Credentials,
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
		deleting:         make(map[string]bool),
		sessionGen:       make(map[string]uint64),
		subs:             make(map[string][]sessionSubscriber),
	}

	m.reaperWG.Add(1)
	go m.reaperLoop()
	return m, nil
}

// PinSession replaces one window's idle-reaper protection.
func (m *SessionManager) PinSession(ownerID, sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pinnedByOwner == nil {
		m.pinnedByOwner = make(map[string]string)
	}
	m.pinnedByOwner[ownerID] = sessionID
}

func (m *SessionManager) UnpinOwner(ownerID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.pinnedByOwner, ownerID)
}

// UpdateCatalog atomically replaces the catalog used for new sessions, context
// window lookups, and per-model image scaling limits.
func (m *SessionManager) UpdateCatalog(cat *config.Catalog) {
	m.mu.Lock()
	m.catalog = cat
	m.configRev++
	m.mu.Unlock()
}

// UpdateCatalogAtRevision atomically replaces the catalog only when rev is zero
// or strictly newer than/equal to the last applied revision, preventing delayed
// broadcasts from regressing runtime routing or lookups.
func (m *SessionManager) UpdateCatalogAtRevision(cat *config.Catalog, rev uint64) {
	m.mu.Lock()
	if rev > 0 && rev < m.catalogRev {
		m.mu.Unlock()
		return
	}
	m.catalog = cat
	if rev > m.catalogRev {
		m.catalogRev = rev
	}
	m.configRev++
	m.mu.Unlock()
}

func (m *SessionManager) currentConfigRev() uint64 {
	m.mu.RLock()
	rev := m.configRev
	m.mu.RUnlock()
	return rev
}

func (m *SessionManager) currentCatalog() *config.Catalog {
	m.mu.RLock()
	cat := m.catalog
	m.mu.RUnlock()
	return cat
}

// CreateSession validates opts.Cwd, creates a new persisted agent session,
// attaches event/approval plumbing, and returns its initial SessionSnapshot.
func (m *SessionManager) CreateSession(ctx context.Context, opts CreateOptions) (*SessionSnapshot, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return nil, gateErr
	}
	defer leave()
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

	model := strings.TrimSpace(opts.Model)
	provider := strings.TrimSpace(opts.Provider)
	cfgRev := m.currentConfigRev()
	appCfg, hasCfg, cat := m.loadConfigAndCatalog()

	lookupModel := model
	if lookupModel == "" {
		lookupModel = strings.TrimSpace(appCfg.DefaultModelID())
	}
	lookupProv := provider
	if lookupProv == "" {
		lookupProv = strings.TrimSpace(appCfg.Provider)
	}
	var matchedEntry *config.ModelEntry
	// Match SDK applyConfigDefaults + lookupAppModelEntry precedence strictly:
	// explicit (or top-level cfg.Provider) provider+ID beats rank-sorted catalog lookup.
	if lookupModel != "" && lookupProv != "" {
		for _, entry := range appCfg.Models {
			if strings.TrimSpace(entry.ID) == lookupModel && strings.EqualFold(strings.TrimSpace(entry.Provider), lookupProv) {
				cp := entry
				matchedEntry = &cp
				break
			}
		}
		if matchedEntry == nil && cat != nil {
			if entry, ok := cat.Lookup(lookupProv, lookupModel); ok {
				cp := entry
				matchedEntry = &cp
			}
		}
	}
	if opts.ExpectedRoot != nil && (matchedEntry == nil || matchedEntry.Provider != provider || matchedEntry.ID != model || model == "" || provider == "") {
		return nil, ErrScheduledConfig
	}
	if matchedEntry == nil && lookupModel != "" {
		for _, entry := range appCfg.Models {
			if strings.TrimSpace(entry.ID) == lookupModel {
				cp := entry
				matchedEntry = &cp
				break
			}
		}
		if matchedEntry == nil && cat != nil {
			if entry, ok := cat.Lookup("", lookupModel); ok {
				cp := entry
				matchedEntry = &cp
			}
		}
	}

	credProvider := ""
	switch {
	case matchedEntry != nil && strings.TrimSpace(matchedEntry.Provider) != "":
		credProvider = strings.TrimSpace(matchedEntry.Provider)
	case provider != "":
		credProvider = provider
	case model == "" && matchedEntry == nil:
		credProvider = strings.TrimSpace(appCfg.Provider)
	}

	if opts.ExpectedRoot != nil {
		if m.configStore != nil && !hasCfg {
			return nil, ErrScheduledConfig
		}
		if !strings.EqualFold(appCfg.Provider, provider) {
			appCfg.APIKey = ""
			appCfg.Credential = ""
		}
		// Pin the exact route in the per-session configuration. Neither
		// lookupCredentialRef nor SDK config defaults may select a wildcard
		// entry for this ID before consulting the approved catalog entry.
		routes := []config.ModelEntry{*matchedEntry}
		for _, entry := range appCfg.Models {
			if strings.TrimSpace(entry.ID) != model {
				routes = append(routes, entry)
			}
		}
		appCfg.Models = routes
		ref := strings.TrimSpace(matchedEntry.Credential)
		if ref == "" {
			ref = strings.TrimSpace(appCfg.Credential)
		}
		if ref != "" && m.creds == nil {
			return nil, ErrScheduledConfig
		}
		if ref == "" && !scheduledKeyAvailable(appCfg, provider) {
			return nil, ErrScheduledConfig
		}
	}
	aOpts, credRef, err := m.buildAgentOptionsFromSnapshot(ctx, appCfg, hasCfg, cat, credProvider, model, lookupModel, false)
	if err != nil && opts.ExpectedRoot != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrScheduledConfig
	}
	if err != nil {
		return nil, err
	}
	aOpts = append(aOpts, agent.WithWorkingDir(cleanedCwd))
	if model != "" {
		aOpts = append(aOpts, agent.WithModel(model))
	}
	if provider != "" {
		aOpts = append(aOpts, agent.WithProvider(provider))
		if matchedEntry != nil {
			aOpts = append(aOpts, agent.WithModelConfig(*matchedEntry))
		}
	} else if model != "" && matchedEntry != nil {
		aOpts = append(aOpts, agent.WithModelConfig(*matchedEntry))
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

	if opts.ExpectedRoot != nil {
		if opts.ExpectedRoot.Identity().Path != cleanedCwd || opts.ExpectedRoot.Validate() != nil {
			return nil, workspace.ErrRootChanged
		}
		if m.currentConfigRev() != cfgRev {
			return nil, ErrScheduledConfig
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	mode := agent.SessionRemindersHostWakeup
	if opts.ExpectedRoot != nil {
		mode = agent.SessionRemindersDisabled
	}
	sess, err := m.newHandleFunc(append(aOpts, agent.WithSessionReminders(mode))...)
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

	cwdInfo, _ := os.Stat(sess.WorkingDir())
	ms = &managedSession{
		scheduledRoot: opts.ExpectedRoot,
		reminders:     reminderState{disabled: opts.ExpectedRoot != nil},
		cwdInfo:       cwdInfo,
		mgr:           m,
		id:            sess.ID(),
		sess:          sess,
		broker:        broker,
		title:         title,
		cwd:           sess.WorkingDir(),
		model:         sess.Model(),
		provider:      sess.Provider(),
		thinkingLevel: sess.ThinkingLevel(),
		leafID:        sess.LeafID(),
		state:         StateIdle,
		configRev:     cfgRev,
		activeCredRef: credRef,
		lastActiveAt:  now,
		stamp:         stamp,
		reducer:       reducer,
	}

	if tr, trErr := m.store.Get(sess.ID()); trErr == nil {
		ms.modelAlias = tr.Header.ModelAlias
	}
	// Subscribe BEFORE publishing ms to m.sessions so no concurrent Send/Close/Delete
	// can miss events or race on ms.unsub.
	unsub := sess.Subscribe(ms.handleAgentEvent)
	snap := ms.snapshot()
	st := snap.Status

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		ms.mu.Lock()
		ms.unsub = unsub
		ms.mu.Unlock()
		ms.closeHandle()
		return nil, agent.ErrSessionClosed
	}
	m.nextHandleEpoch++
	epoch := m.nextHandleEpoch
	ms.mu.Lock()
	ms.epoch = epoch
	ms.armReminderLocked(0)
	snap.Epoch = epoch
	ms.unsub = unsub
	shouldDispatch := ms.enqueueLocked(nil, []GlobalEvent{{SessionID: ms.id, Status: &st, ListDirty: true}})
	ms.mu.Unlock()
	m.sessions[ms.id] = ms
	m.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
	return snap, nil
}

// OpenSession returns the snapshot of an already-open session or resumes it from
// session.Store and replays its history into a timeline.Snapshot.
func (m *SessionManager) OpenSession(ctx context.Context, sessionID string, opts OpenOptions) (*SessionSnapshot, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return nil, gateErr
	}
	defer leave()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return nil, agent.ErrSessionClosed
	}
	if m.deleting[sessionID] {
		m.mu.RUnlock()
		return nil, fmt.Errorf("%w: %s", session.ErrSessionNotFound, sessionID)
	}
	existing := m.sessions[sessionID]
	gen := m.sessionGen[sessionID]
	m.mu.RUnlock()

	if existing != nil {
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
	if m.deleting[sessionID] || m.sessionGen[sessionID] != gen {
		m.mu.Unlock()
		ms.closeHandle()
		return nil, fmt.Errorf("%w: %s", session.ErrSessionNotFound, sessionID)
	}
	if winner, exists := m.sessions[sessionID]; exists {
		m.mu.Unlock()
		ms.closeHandle()
		winner.touch(m.clock())
		return winner.snapshot(), nil
	}
	m.nextHandleEpoch++
	epoch := m.nextHandleEpoch
	ms.mu.Lock()
	ms.epoch = epoch
	ms.armReminderLocked(0)
	snap.Epoch = epoch
	st := snap.Status
	shouldDispatch := ms.enqueueLocked(nil, []GlobalEvent{{SessionID: sessionID, Status: &st}})
	ms.mu.Unlock()
	m.sessions[sessionID] = ms
	m.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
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

	targetProvider := res.ActiveProvider
	if targetProvider == "" {
		targetProvider = tr.Header.Provider
	}
	targetAlias := res.ActiveModelAlias
	targetModel := res.ActiveModel
	if targetModel == "" {
		targetModel = tr.Header.Model
		if targetAlias == "" {
			targetAlias = tr.Header.ModelAlias
		}
	}
	cfgRev := m.currentConfigRev()
	aOpts, credRef, err := m.buildAgentOptionsForTarget(ctx, targetProvider, targetAlias, targetModel)
	if err != nil {
		return nil, nil, err
	}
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

	sess, err := m.resumeHandleFunc(ctx, m.store, sessionID, append(aOpts, agent.WithSessionReminders(agent.SessionRemindersHostWakeup))...)
	if err != nil {
		return nil, nil, err
	}

	if win := m.lookupContextWindow(sess.Provider(), sess.Model()); win > 0 {
		timeline.ApplyContextWindow(&replayed.Usage, win)
	}

	stamp := stampFromTranscript(tr, sess.LeafID())
	reducer := timeline.NewReducer(m.clock)
	m.restoreProofs(sessionID, sess.WorkingDir(), replayed)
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

	cwdInfo, _ := os.Stat(cwd)
	ms = &managedSession{
		cwdInfo:       cwdInfo,
		mgr:           m,
		id:            sessionID,
		sess:          sess,
		broker:        broker,
		title:         title,
		cwd:           cwd,
		model:         sess.Model(),
		modelAlias:    targetAlias,
		provider:      sess.Provider(),
		thinkingLevel: sess.ThinkingLevel(),
		leafID:        sess.LeafID(),
		state:         StateIdle,
		configRev:     cfgRev,
		activeCredRef: credRef,
		hasSentMsg:    hasUserMsg,
		lastActiveAt:  m.clock(),
		stamp:         stamp,
		reducer:       reducer,
	}

	// Subscribe BEFORE returning ms so callers can safely publish it into m.sessions.
	unsub := sess.Subscribe(ms.handleAgentEvent)
	ms.mu.Lock()
	ms.unsub = unsub
	ms.mu.Unlock()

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
	return m.send(ctx, sessionID, req, nil)
}

func (m *SessionManager) send(ctx context.Context, sessionID string, req SendRequest, wait *scheduledWait) error {
	leave, e := workspace.Admit()
	if e != nil {
		return e
	}
	defer leave()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 && len(req.Terminal) == 0 {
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
	if wait != nil && (ms.scheduledRoot != wait.root || ms.leafID != "" || ms.hasSentMsg || ms.provider != wait.provider || ms.model != wait.model || ms.cwd != wait.root.Identity().Path) {
		ms.mu.Unlock()
		return ErrScheduledConfig
	}
	ms.scheduledRoot = nil
	ms.stopReminderLocked()
	ms.runInFlight = true
	baseStamp := ms.stamp
	explicitRoot := ms.explicitRoot
	provider := ms.provider
	model := ms.model
	ms.mu.Unlock()

	sess := ms.handle()
	sessLeaf := sess.LeafID()

	releaseBusy := func() {
		ms.mu.Lock()
		ms.runInFlight = false
		ms.armReminderLocked(0)
		ms.mu.Unlock()
	}

	// Optimistic concurrency check before sending.
	currentStamp, err := readStoreStamp(m.store, sessionID, sessLeaf, explicitRoot && sessLeaf == "")
	if err != nil {
		releaseBusy()
		return err
	}
	if conflictsBeforeSend(baseStamp, currentStamp) {
		ms.markConflictAndClear(false, false)
		return ErrExternalConflict
	}

	if wait != nil && ms.isForceRefreshOrStale() {
		releaseBusy()
		return ErrScheduledConfig
	}
	if wait == nil {
		if err := ms.refreshHandleIfStale(ctx); err != nil {
			releaseBusy()
			return err
		}
		sess = ms.handle()
	} else {
		if sess.WorkingDir() != wait.root.Identity().Path || wait.root.Validate() != nil {
			releaseBusy()
			return workspace.ErrRootChanged
		}
		if sessLeaf != "" || sess.Model() != wait.model || sess.Provider() != wait.provider {
			releaseBusy()
			return ErrScheduledConfig
		}
		unchanged, release, err := gitx.WatchDirectory(sess.WorkingDir())
		if err != nil {
			releaseBusy()
			return workspace.ErrRootChanged
		}
		defer release()
		return m.startPrepared(ms, sess, preparedSend{consume: unchanged, request: req, parts: []agent.ContentPart{agent.TextPart(req.Text)}, stamp: currentStamp, wait: wait})
	}
	// Keep prompt bodies and generated file hints out of the sidebar title.
	rawTitle := req.Text
	parts, imgRefs, err := m.prepareContentParts(ctx, ms.cwd, provider, model, &req, SendRequest{})
	if err != nil {
		releaseBusy()
		return err
	}

	// Content preparation may involve files, extensions and image scaling.
	// Verify after it, then observe directory moves up to SDK admission.
	var consume func() bool

	if tree := SelectedTree(ctx); tree != nil {
		consume, err = tree.Handoff(ctx, sess.WorkingDir())
		if err != nil {
			releaseBusy()
			return err
		}

	}
	return m.startPrepared(ms, sess, preparedSend{consume: consume, request: req, title: rawTitle, parts: parts, images: imgRefs, stamp: currentStamp})
}

type preparedSend struct {
	consume  func() bool
	request  SendRequest
	title    string
	parts    []agent.ContentPart
	images   []timeline.ImageRef
	stamp    storeStamp
	wait     *scheduledWait
	reminder bool
	guard    func(context.Context, string, func()) bool
}

// The streaming goroutine consumes the selection before publishing any
// optimistic state. Send waits only for admission, never for the stream.
func (m *SessionManager) startPrepared(ms *managedSession, sess sessionHandle, p preparedSend) error {
	sessionID := ms.id
	req, rawTitle, imgRefs, currentStamp := p.request, p.title, p.images, p.stamp
	var autoTitle string
	var shouldDispatch bool
	ready := make(chan error, 1)
	go func() {
		var err error
		if p.wait != nil {
			err = p.wait.root.Validate()
		}
		var runID uint64
		runCtx, runCancel := context.WithCancel(m.baseCtx)
		defer runCancel()
		runDone := make(chan struct{})
		admit := func() {
			m.mu.Lock()
			ms.mu.Lock()
			if p.wait != nil && err == nil {
				err = p.wait.ctx.Err()
				if ms.configRev != m.configRev {
					err = ErrScheduledConfig
				}
			}
			if p.reminder && (m.remindersPaused.Load() || ms.configRev != m.configRev || m.baseCtx.Err() != nil) {
				err = agent.ErrSessionBusy
			}
			if m.closed || ms.closed {
				err = agent.ErrSessionClosed
			} else if p.consume != nil && !p.consume() {
				err = gitx.ErrStale
				if p.wait != nil {
					err = workspace.ErrRootChanged
				}
			}
			if err != nil {
				ms.runInFlight = false
				ms.scheduleReminderLocked(reminderRetry)
				ms.mu.Unlock()
				m.mu.Unlock()
				return
			}
			if p.reminder {
				ms.reminders.starting = req.Text
				ms.reminders.queue = ms.reminders.queue[1:]
				ms.reminders.warning = ""
			}
			ms.state = StateRunning
			ms.lastActiveAt = m.clock()
			ms.lastError = ""
			ms.preRunStamp = currentStamp
			ms.beginResultLocked()
			runID = ms.runID
			ms.runCancel = runCancel
			ms.runDone = runDone

			var events []SessionEvent
			if !p.reminder {
				userPatch := ms.reducer.AppendUser(timeline.UserItem{Text: req.Text, Images: imgRefs, TerminalParts: req.TerminalParts, ReferenceHint: req.ReferenceHint})
				events = append(events, SessionEvent{SessionID: sessionID, Kind: SessionEventPatch, Patch: &userPatch})
			}

			if !ms.hasSentMsg && ms.title == "" {
				if trimmed := strings.TrimSpace(rawTitle); trimmed != "" {
					autoTitle = truncateTitle(trimmed, 80)
					ms.title = autoTitle
				}
			}
			ms.hasSentMsg = true
			st := ms.statusLocked()
			shouldDispatch = ms.enqueueLocked(
				append(events, SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st}),
				[]GlobalEvent{{SessionID: sessionID, Status: &st}},
			)

			m.bgWG.Add(1)
			if autoTitle != "" {
				m.bgWG.Add(1)
			}
			ms.mu.Unlock()
			m.mu.Unlock()
		}
		if p.guard == nil {
			admit()
		} else {
			// Treat a missing callback as a refusal. Only the admission transition
			// registers bgWG work and assigns a run ID.
			p.guard(m.baseCtx, sessionID, admit)
			if err == nil && runID == 0 {
				ms.mu.Lock()
				ms.runInFlight = false
				ms.armReminderLocked(reminderRetry)
				ms.mu.Unlock()
				err = agent.ErrSessionBusy
			}
		}
		if err != nil {
			ready <- err
			return
		}
		defer m.bgWG.Done()
		defer close(runDone)
		if p.wait != nil {
			stop := context.AfterFunc(p.wait.ctx, runCancel)
			defer stop()
			if p.wait.ctx.Err() != nil {
				runCancel()
			}
		}
		ready <- nil
		runErr := runCtx.Err()
		if runErr == nil || p.wait != nil {
			_, runErr = sess.StreamContent(runCtx, p.parts, nil)
		}
		if p.reminder && ms.reminderRejected(runErr) {
			return
		}
		result := ms.finishRun(runErr)
		if p.wait != nil {
			p.wait.done <- RunResult{SessionID: sessionID, RunID: runID, Outcome: result}
		}
	}()
	if e := <-ready; e != nil {
		return e
	}
	// Start registered background goroutines BEFORE flushing callbacks so a
	// subscriber calling Close() synchronously inside StateRunning cannot
	// deadlock waiting on unstarted bgWG work.
	if autoTitle != "" {
		go func(id, title string) {
			defer m.bgWG.Done()
			if err := session.UpdateTitle(m.store, id, title); err == nil {
				ms.mu.Lock()
				sd := ms.enqueueLocked(nil, []GlobalEvent{{SessionID: id, ListDirty: true}})
				ms.mu.Unlock()
				if sd {
					ms.flushEvents()
				}
			}
		}(sessionID, autoTitle)
	}

	if shouldDispatch {
		ms.flushEvents()
	}
	return nil
}

func (ms *managedSession) finishRun(runErr error) RunOutcome {
	ms.mu.Lock()
	// Close admission before settling. A reserved SDK enqueue may re-enter
	// handleAgentEvent, so wait without either manager or session lock. The
	// run stays busy through row insertion and the final entry-ID sync.
	ms.finishing = true
	if ms.enqueuing > 0 {
		drained := make(chan struct{})
		ms.enqueueDrained = drained
		ms.mu.Unlock()
		select {
		case <-drained:
		case <-ms.mgr.baseCtx.Done():
			// A queue event subscriber can call Close synchronously.
			return RunAborted
		}
		ms.mu.Lock()
	}
	var fallbackDispatch bool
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
		fallbackPatches := ms.reducer.Apply(agent.AgentSettledEvent{
			Reason: reason,
			Error:  errMsg,
		})
		if len(fallbackPatches) > 0 {
			fbEvents := make([]SessionEvent, len(fallbackPatches))
			for i := range fallbackPatches {
				p := fallbackPatches[i]
				fbEvents[i] = SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: &p}
			}
			fallbackDispatch = ms.enqueueLocked(fbEvents, nil)
		}
	}
	live := ms.liveEdits
	ms.liveEdits = nil
	preRun := ms.preRunStamp
	ms.mu.Unlock()

	if fallbackDispatch {
		ms.flushEvents()
	}

	sessLeaf := ms.handle().LeafID()
	ms.mu.Lock()
	explicitRoot := ms.explicitRoot && sessLeaf == ""
	ms.mu.Unlock()

	// Post-run optimistic conflict check and lightweight tree/EntryID sync.
	tr, readErr := ms.mgr.store.Get(ms.id)
	postStamp, stampErr, treeSync, replayed := ms.treeSyncFrom(tr, readErr, sessLeaf, explicitRoot)
	if stampErr == nil && !conflictsAfterRun(preRun, sessLeaf, postStamp) {
		ms.saveProofs(preRun.EntryCount, live, replayed)
	}
	var sessEvents []SessionEvent
	detectedConflict := false

	ms.mu.Lock()
	ms.leafID = sessLeaf
	ms.explicitRoot = explicitRoot
	if treeSync != nil {
		if ms.reminders.busyClaim && !conflictsAfterRun(preRun, sessLeaf, postStamp) && len(tr.Entries) > preRun.EntryCount {
			fresh := make(map[string]bool)
			for _, entry := range tr.Entries[preRun.EntryCount:] {
				fresh[entry.ID] = true
			}
			if patch := ms.reducer.RestoreFollowUps(ms.reminders.runStart, replayed.Items, fresh); patch != nil {
				sessEvents = append(sessEvents, SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: patch})
			}
		}
		bindings := ms.reducer.SyncEntryIDs(replayed.Items, sessLeaf, treeSync.Tree)
		treeSync.EntryByID = bindings
		sessEvents = append(sessEvents, SessionEvent{
			SessionID: ms.id,
			Kind:      SessionEventTreeUpdated,
			Tree:      treeSync,
		})
	}
	if stampErr == nil {
		ms.stamp = postStamp
		if conflictsAfterRun(preRun, sessLeaf, postStamp) && !ms.hasConflict {
			ms.hasConflict = true
			detectedConflict = true
			p := ms.reducer.AppendNotice(timeline.NoticeWarning, timeline.NoticeConflict, "检测到外部修改冲突", externalConflictMessage)
			sessEvents = append(sessEvents, SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: &p})
		}
	}
	ms.state = StateIdle
	ms.runInFlight = false
	ms.runCancel = nil
	ms.runDone = nil
	ms.lastActiveAt = ms.mgr.clock()
	ms.armReminderLocked(0)
	st := ms.statusLocked()
	if detectedConflict {
		sessEvents = append(sessEvents, SessionEvent{
			SessionID: ms.id,
			Kind:      SessionEventConflict,
			Message:   externalConflictMessage,
		})
	}
	sessEvents = append(sessEvents, SessionEvent{SessionID: ms.id, Kind: SessionEventStatus, Status: &st})
	outcome := ms.resultLocked(runErr)
	shouldDispatch := ms.enqueueLocked(sessEvents, []GlobalEvent{{SessionID: ms.id, Status: &st, ListDirty: detectedConflict, RunID: ms.runID, Outcome: outcome}})
	ms.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
	return outcome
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
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 && len(req.Terminal) == 0 {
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
	if ms.state == StateIdle || !ms.runInFlight || ms.finishing || ms.settledSeen {
		ms.mu.Unlock()
		return agent.ErrSessionIdle
	}
	runID := ms.runID
	provider := ms.provider
	model := ms.model
	ms.mu.Unlock()

	parts, imgRefs, err := m.prepareContentParts(ctx, ms.cwd, provider, model, &req, SendRequest{})
	if err != nil {
		return err
	}

	// Resolving a reference can outlast the run that accepted this input.
	ms.mu.Lock()
	if ms.closed || ms.state == StateIdle || !ms.runInFlight || ms.finishing || ms.settledSeen || ms.runID != runID {
		ms.mu.Unlock()
		return agent.ErrSessionIdle
	}
	ms.enqueuing++
	sess := ms.sess
	ms.mu.Unlock()
	if isSteer {
		err = sess.SteerContent(ctx, parts)
	} else {
		err = sess.FollowUpContent(ctx, parts)
	}

	ms.mu.Lock()
	ms.enqueuing--
	if ms.enqueuing == 0 && ms.enqueueDrained != nil {
		close(ms.enqueueDrained)
		ms.enqueueDrained = nil
	}
	if err != nil || ms.closed {
		ms.mu.Unlock()
		if err != nil {
			return err
		}
		return agent.ErrSessionClosed
	}
	kind := "follow_up"
	if isSteer {
		kind = "steer"
	}
	ms.lastActiveAt = m.clock()
	patch := ms.reducer.AppendUser(timeline.UserItem{Text: req.Text, Images: imgRefs, TerminalParts: req.TerminalParts, ReferenceHint: req.ReferenceHint, Queued: kind})
	shouldDispatch := ms.enqueueLocked([]SessionEvent{{SessionID: sessionID, Kind: SessionEventPatch, Patch: &patch}}, nil)
	ms.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
	return nil
}

// Abort cancels the active run (including a run that has been announced as
// StateRunning before its StreamContent goroutine enters the SDK) and any
// pending approvals for sessionID.
func (m *SessionManager) Abort(sessionID string) error {
	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}
	ms.mu.Lock()
	ms.aborted = true
	cancel := ms.runCancel
	sess := ms.sess
	ms.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	sess.Abort()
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

// SetModel switches the active model for an idle session after verifying the
// persisted session has not diverged externally.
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
	preStamp, err := ms.beginIdleWriteOp(false)
	if err != nil {
		return err
	}

	// Pre-resolve the target credential BEFORE mutating persisted session state
	// whenever the requested model ID matches an unambiguous configured entry,
	// so missing/broken target credentials fail cleanly without moving LeafID.
	if m.creds != nil {
		appCfg, _, cat := m.loadConfigAndCatalog()
		if err := m.precheckUniqueModelCredential(ctx, appCfg, cat, model); err != nil {
			ms.abortIdleWriteOp()
			return err
		}
	}

	// If the handle is stale, rebuild it WITHOUT resolving the old model's
	// credential so sess.SetModel always sees newly added endpoints/catalog
	// while never trapping the user when the old model's credential was deleted.
	if ms.isForceRefreshOrStale() {
		ms.mu.Lock()
		curProv, curAlias, curMod := ms.provider, ms.modelAlias, ms.model
		curLeaf, curRoot := ms.leafID, ms.explicitRoot
		ms.mu.Unlock()
		if bProv, bAlias, bModel, idErr := m.resolveBranchModelIdentity(sessionID, curLeaf, curRoot); idErr == nil {
			curProv, curAlias, curMod = bProv, bAlias, bModel
		}
		if rbErr := ms.rebuildHandleForIdentity(ctx, m.currentConfigRev(), curLeaf, curRoot, curProv, curAlias, curMod, true); rbErr != nil {
			ms.abortIdleWriteOp()
			return rbErr
		}
	}

	sess := ms.handle()
	opErr := sess.SetModel(model, opts...)
	sessLeaf := sess.LeafID()
	ms.mu.Lock()
	explicitRoot := ms.explicitRoot && sessLeaf == ""
	prevCredRef := ms.activeCredRef
	ms.mu.Unlock()

	newModel := sess.Model()
	newProvider := sess.Provider()
	newThinking := sess.ThinkingLevel()
	newAlias := ""
	if opErr == nil {
		if bProv, bAlias, bModel, idErr := m.resolveBranchModelIdentity(sessionID, sessLeaf, explicitRoot); idErr == nil {
			if bProv != "" {
				newProvider = bProv
			}
			if bModel != "" {
				newModel = bModel
			}
			newAlias = bAlias
		}
	}

	setModelSucceeded := opErr == nil
	if setModelSucceeded && m.creds != nil {
		appCfg, _, cat := m.loadConfigAndCatalog()
		newCredRef := m.lookupCredentialRef(appCfg, cat, newProvider, newAlias, newModel)
		// Rebuild a clean SDK handle whenever a named credential is involved
		// (A->B, A->none, none->B, or rotation) so overrides never leak across models.
		if newCredRef != prevCredRef || newCredRef != "" || ms.isForceRefreshOrStale() {
			if rbErr := ms.rebuildHandleForIdentity(ctx, m.currentConfigRev(), sessLeaf, explicitRoot, newProvider, newAlias, newModel, false); rbErr != nil {
				ms.mu.Lock()
				ms.forceRefresh = true
				ms.mu.Unlock()
				opErr = rbErr
			} else {
				sess = ms.handle()
				newModel = sess.Model()
				newProvider = sess.Provider()
				newThinking = sess.ThinkingLevel()
			}
		}
	} else if setModelSucceeded && ms.isForceRefreshOrStale() {
		if rbErr := ms.rebuildHandleForIdentity(ctx, m.currentConfigRev(), sessLeaf, explicitRoot, newProvider, newAlias, newModel, false); rbErr != nil {
			ms.mu.Lock()
			ms.forceRefresh = true
			ms.mu.Unlock()
			opErr = rbErr
		} else {
			sess = ms.handle()
			newModel = sess.Model()
			newProvider = sess.Provider()
			newThinking = sess.ThinkingLevel()
		}
	}

	postStamp, stampErr, treeSync, replayed := ms.readTreeSync(sessLeaf, explicitRoot)

	// Whenever SDK SetModel itself succeeded and persisted model_change, ALWAYS
	// keep ms.model/provider/modelAlias synchronized with persisted state even if
	// subsequent handle rebuild failed, so retries never resolve the old model's key.
	var onSuccess func()
	if setModelSucceeded {
		onSuccess = func() {
			ms.model = newModel
			ms.modelAlias = newAlias
			ms.provider = newProvider
			ms.thinkingLevel = newThinking
		}
	}
	ms.finishIdleWriteOpWithSync(preStamp, sessLeaf, explicitRoot, postStamp, stampErr, opErr, treeSync, replayed, onSuccess, false)
	return opErr
}

// SetThinkingLevel updates the reasoning effort level for an idle session after
// verifying the persisted session has not diverged externally.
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
	preStamp, err := ms.beginIdleWriteOp(false)
	if err != nil {
		return err
	}

	sess := ms.handle()
	opErr := sess.SetThinkingLevel(level)
	sessLeaf := sess.LeafID()
	ms.mu.Lock()
	explicitRoot := ms.explicitRoot && sessLeaf == ""
	ms.mu.Unlock()
	postStamp, stampErr, treeSync, replayed := ms.readTreeSync(sessLeaf, explicitRoot)

	ms.finishIdleWriteOp(preStamp, sessLeaf, explicitRoot, postStamp, stampErr, opErr, treeSync, replayed, func() {
		ms.thinkingLevel = sess.ThinkingLevel()
	}, false)
	return opErr
}

// Compact manually compacts context on an idle session after verifying the
// persisted session has not diverged externally.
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
	preStamp, err := ms.beginIdleWriteOp(true)
	if err != nil {
		return nil, err
	}
	if refreshErr := ms.refreshHandleIfStale(ctx); refreshErr != nil {
		ms.abortIdleWriteOp()
		return nil, refreshErr
	}

	ms.mu.Lock()
	startSt := ms.statusLocked()
	shouldDispatch := ms.enqueueLocked(
		[]SessionEvent{{SessionID: sessionID, Kind: SessionEventStatus, Status: &startSt}},
		[]GlobalEvent{{SessionID: sessionID, Status: &startSt}},
	)
	ms.mu.Unlock()
	if shouldDispatch {
		ms.flushEvents()
	}

	var cOpts []agent.CompactOption
	if strings.TrimSpace(instructions) != "" {
		cOpts = append(cOpts, agent.WithCompactInstructions(instructions))
	}
	sess := ms.handle()
	res, opErr := sess.Compact(ctx, cOpts...)
	sessLeaf := sess.LeafID()
	ms.mu.Lock()
	explicitRoot := ms.explicitRoot && sessLeaf == ""
	ms.mu.Unlock()
	postStamp, stampErr, treeSync, replayed := ms.readTreeSync(sessLeaf, explicitRoot)

	ms.finishIdleWriteOp(preStamp, sessLeaf, explicitRoot, postStamp, stampErr, opErr, treeSync, replayed, nil, true)
	return res, opErr
}

// ReloadSession closes the existing in-memory handle (if idle), clears any
// conflict flag, replays fresh state from session.Store, and broadcasts SessionEventReloaded.
func (m *SessionManager) ReloadSession(ctx context.Context, sessionID string) (*SessionSnapshot, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return nil, gateErr
	}
	defer leave()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, agent.ErrSessionClosed
	}
	if m.deleting[sessionID] {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", session.ErrSessionNotFound, sessionID)
	}
	old, exists := m.sessions[sessionID]
	if exists {
		old.mu.Lock()
		if old.state != StateIdle || old.runInFlight || old.opInFlight {
			old.mu.Unlock()
			m.mu.Unlock()
			return nil, agent.ErrSessionBusy
		}
		old.closed = true
		old.stopReminderLocked()
		delete(m.sessions, sessionID)
		old.mu.Unlock()
	}
	m.sessionGen[sessionID]++
	gen := m.sessionGen[sessionID]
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
	if m.deleting[sessionID] || m.sessionGen[sessionID] != gen {
		m.mu.Unlock()
		ms.closeHandle()
		return nil, fmt.Errorf("%w: %s", session.ErrSessionNotFound, sessionID)
	}
	if winner, ok := m.sessions[sessionID]; ok {
		m.mu.Unlock()
		ms.closeHandle()
		return winner.snapshot(), nil
	}
	m.nextHandleEpoch++
	epoch := m.nextHandleEpoch
	ms.mu.Lock()
	ms.epoch = epoch
	ms.armReminderLocked(0)
	snap.Epoch = epoch
	st := snap.Status
	shouldDispatch := ms.enqueueLocked(
		[]SessionEvent{
			{SessionID: sessionID, Kind: SessionEventReloaded, Snapshot: snap},
			{SessionID: sessionID, Kind: SessionEventStatus, Status: &st},
		},
		[]GlobalEvent{{SessionID: sessionID, Status: &st, ListDirty: true}},
	)
	ms.mu.Unlock()
	m.sessions[sessionID] = ms
	m.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
	return snap, nil
}

// DeleteSession closes an idle session handle (if loaded) and deletes it from
// session.Store while blocking concurrent Open/Reload for the same session ID.
func (m *SessionManager) DeleteSession(ctx context.Context, sessionID string) error {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return gateErr
	}
	defer leave()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	if m.deleting[sessionID] {
		m.mu.Unlock()
		return agent.ErrSessionBusy
	}
	old, exists := m.sessions[sessionID]
	if exists {
		old.mu.Lock()
		if old.state != StateIdle || old.runInFlight || old.opInFlight {
			old.mu.Unlock()
			m.mu.Unlock()
			return agent.ErrSessionBusy
		}
		old.closed = true
		old.stopReminderLocked()
		delete(m.sessions, sessionID)
		old.mu.Unlock()
	}
	m.deleting[sessionID] = true
	m.sessionGen[sessionID]++
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.deleting, sessionID)
		m.mu.Unlock()
	}()

	if old != nil {
		old.closeHandle()
	}

	if err := m.store.Delete(sessionID); err != nil {
		return err
	}

	if m.reviewDir != "" {
		_ = os.Remove(m.reviewFile(sessionID))
	}
	m.emitSession(SessionEvent{SessionID: sessionID, Kind: SessionEventDeleted})
	m.emitGlobal(GlobalEvent{SessionID: sessionID, ListDirty: true, Deleted: true, RunID: runSequence.Load()})
	return nil
}

// SessionStored checks persistent identity even when the idle reaper has
// released the handle. Call from a worker, never from a window callback.
func (m *SessionManager) SessionStored(id string) (bool, error) {
	_, err := m.store.Get(id)
	if errors.Is(err, session.ErrSessionNotFound) {
		return false, nil
	}
	return err == nil, err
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

	return m.makeUnsub(sessionID, id)
}

// SubscribeSnapshot atomically registers fn for sessionID's future events and
// captures the current SessionSnapshot under m.mu -> ms.mu. Every mutation
// already reflected in snap has Seq <= snap.Seq, and every subsequent mutation
// is guaranteed to be delivered to fn with Seq > snap.Seq.
func (m *SessionManager) SubscribeSnapshot(sessionID string, fn func(SessionEvent)) (*SessionSnapshot, func(), error) {
	if fn == nil {
		return nil, nil, fmt.Errorf("runner: subscriber callback must not be nil")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil, agent.ErrSessionClosed
	}
	ms := m.sessions[sessionID]
	if ms == nil {
		m.mu.Unlock()
		return nil, nil, ErrSessionNotOpen
	}
	m.nextSubID++
	id := m.nextSubID
	m.subs[sessionID] = append(m.subs[sessionID], sessionSubscriber{id: id, fn: fn})
	ms.mu.Lock()
	snap := ms.snapshotLocked()
	ms.mu.Unlock()
	m.mu.Unlock()

	return snap, m.makeUnsub(sessionID, id), nil
}

func (m *SessionManager) makeUnsub(sessionID string, id uint64) func() {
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
			ms.stopReminderLocked()
			handles = append(handles, ms)
			ms.mu.Unlock()
			delete(m.sessions, id)
		}
		m.mu.Unlock()

		for _, ms := range handles {
			ms.mu.Lock()
			cancel := ms.runCancel
			sess := ms.sess
			ms.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			sess.Abort()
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
	var patches []timeline.Patch
	if _, started := ev.(agent.AgentStartEvent); started && ms.reminders.starting != "" {
		patches = append(patches, ms.reducer.AppendUserMessage(ms.reminders.starting, nil, ""))
		ms.reminders.starting = ""
	}
	if len(patches) == 0 {
		patches = ms.reducer.Apply(ev)
	} else {
		patches = append(patches, ms.reducer.Apply(ev)...)
	}
	if _, ok := ev.(agent.ToolExecutionEndEvent); ok && ms.runInFlight && !ms.finishing {
		for _, p := range patches {
			if p.Item == nil {
				continue
			}
			tc := p.Item.ToolCall
			if tc == nil {
				continue
			}
			if path, _ := tc.ReviewPath(ms.cwd); path != "" {
				if ms.liveEdits == nil {
					ms.liveEdits = map[string]string{}
				}
				ms.liveEdits[tc.ToolCallID] = digest(tc.ToolName, tc.ArgumentPath())
			}
		}
	}
	prevState := ms.state
	prevErr := ms.lastError
	statusChanged := false

	switch e := ev.(type) {
	case agent.ReminderUpdateEvent:
		if e.Action == "claimed" && ms.state == StateRunning && !ms.reminders.claiming {
			ms.reminders.busyClaim = true
		}
		ms.armReminderLocked(0)
		statusChanged = !ms.reminders.claiming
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
		if e.Reason == "aborted" {
			ms.aborted = true
		}
		if e.Reason == "error" {
			ms.failed = true
		}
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
	resolved, isApRes := ev.(agent.ApprovalResolvedEvent)
	if isApRes {
		statusChanged = true
	}

	sessEvents := make([]SessionEvent, 0, len(patches)+1)
	for i := range patches {
		p := patches[i]
		sessEvents = append(sessEvents, SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: &p})
	}
	var globalEvents []GlobalEvent
	if statusChanged {
		st := ms.statusLocked()
		sessEvents = append(sessEvents, SessionEvent{SessionID: ms.id, Kind: SessionEventStatus, Status: &st})
		globalEvents = []GlobalEvent{{
			SessionID: ms.id, Status: &st,
			DirectoryTrustChanged: isApRes && resolved.Allowed && resolved.Scope == agent.ApprovalScopeDirectory,
		}}
		if req, ok := ev.(agent.ApprovalRequiredEvent); ok {
			globalEvents[0].ApprovalID = req.ApprovalID
			globalEvents[0].ApprovalOrder = ms.broker.orderOf(req.ApprovalID)
		}
	}
	shouldDispatch := ms.enqueueLocked(sessEvents, globalEvents)
	ms.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
}

func (ms *managedSession) onPendingApprovalChange(_ int) {
	ms.mu.Lock()
	if ms.closed || !ms.runInFlight {
		ms.mu.Unlock()
		return
	}
	if ms.broker.PendingCount() > 0 {
		ms.state = StateAwaitingApproval
	} else if ms.state == StateAwaitingApproval {
		ms.state = StateRunning
	}
	st := ms.statusLocked()
	shouldDispatch := ms.enqueueLocked(
		[]SessionEvent{{SessionID: ms.id, Kind: SessionEventStatus, Status: &st}},
		[]GlobalEvent{{SessionID: ms.id, Status: &st}},
	)
	ms.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
}

func (ms *managedSession) beginIdleWriteOp(compacting bool) (storeStamp, error) {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return storeStamp{}, agent.ErrSessionClosed
	}
	if ms.state != StateIdle || ms.runInFlight || ms.opInFlight {
		ms.mu.Unlock()
		return storeStamp{}, agent.ErrSessionBusy
	}
	if ms.hasConflict {
		ms.mu.Unlock()
		return storeStamp{}, ErrExternalConflict
	}
	ms.scheduledRoot = nil
	ms.stopReminderLocked()
	ms.opInFlight = true
	baseStamp := ms.stamp
	explicitRoot := ms.explicitRoot
	if compacting {
		ms.operationID = runSequence.Add(1)
		ms.state = StateCompacting
	}
	ms.mu.Unlock()

	sessLeaf := ms.handle().LeafID()
	currentStamp, err := readStoreStamp(ms.mgr.store, ms.id, sessLeaf, explicitRoot && sessLeaf == "")
	if err != nil {
		ms.mu.Lock()
		ms.opInFlight = false
		if compacting {
			ms.state = StateIdle
		}
		ms.armReminderLocked(0)
		ms.mu.Unlock()
		return storeStamp{}, err
	}
	if conflictsBeforeSend(baseStamp, currentStamp) {
		ms.markConflictAndClear(true, compacting)
		return storeStamp{}, ErrExternalConflict
	}
	return currentStamp, nil
}

func (ms *managedSession) readTreeSync(sessLeaf string, explicitRoot bool) (storeStamp, error, *TreeUpdate, timeline.Snapshot) {
	tr, getErr := ms.mgr.store.Get(ms.id)
	return ms.treeSyncFrom(tr, getErr, sessLeaf, explicitRoot)
}

func (ms *managedSession) treeSyncFrom(tr *session.Transcript, getErr error, sessLeaf string, explicitRoot bool) (storeStamp, error, *TreeUpdate, timeline.Snapshot) {
	if getErr != nil {
		return storeStamp{}, getErr, nil, timeline.Snapshot{}
	}
	postStamp := stampFromTranscriptAt(tr, sessLeaf, explicitRoot)
	var (
		treeSync *TreeUpdate
		replayed timeline.Snapshot
	)
	if explicitRoot && sessLeaf == "" {
		if snap, repErr := timeline.FromTranscriptAtLeaf(tr, nil, "", true); repErr == nil {
			replayed = snap
			treeSync = &TreeUpdate{
				LeafID: "",
				Tree:   snap.Tree,
			}
		}
		return postStamp, nil, treeSync, replayed
	}
	if res, resErr := ms.mgr.store.ResolveBranch(ms.id, sessLeaf); resErr == nil {
		if snap, repErr := timeline.FromTranscriptAtLeaf(tr, res, sessLeaf, false); repErr == nil {
			replayed = snap
			treeSync = &TreeUpdate{
				LeafID: sessLeaf,
				Tree:   snap.Tree,
			}
		}
	}
	return postStamp, nil, treeSync, replayed
}

func (ms *managedSession) finishIdleWriteOp(
	preStamp storeStamp,
	sessLeaf string,
	explicitRoot bool,
	postStamp storeStamp,
	stampErr error,
	opErr error,
	treeSync *TreeUpdate,
	replayed timeline.Snapshot,
	onSuccess func(),
	alwaysEmitStatus bool,
) {
	var syncFn func()
	if opErr == nil {
		syncFn = onSuccess
	}
	ms.finishIdleWriteOpWithSync(preStamp, sessLeaf, explicitRoot, postStamp, stampErr, opErr, treeSync, replayed, syncFn, alwaysEmitStatus)
}

func (ms *managedSession) finishIdleWriteOpWithSync(
	preStamp storeStamp,
	sessLeaf string,
	explicitRoot bool,
	postStamp storeStamp,
	stampErr error,
	opErr error,
	treeSync *TreeUpdate,
	replayed timeline.Snapshot,
	syncState func(),
	alwaysEmitStatus bool,
) {
	var sessEvents []SessionEvent
	detectedConflict := false

	ms.mu.Lock()
	ms.opInFlight = false
	ms.state = StateIdle
	if syncState != nil {
		syncState()
	}
	if stampErr == nil {
		ms.leafID = sessLeaf
		ms.explicitRoot = explicitRoot
		ms.stamp = postStamp
		if opErr == nil && treeSync != nil {
			bindings := ms.reducer.SyncEntryIDs(replayed.Items, sessLeaf, treeSync.Tree)
			treeSync.EntryByID = bindings
			sessEvents = append(sessEvents, SessionEvent{
				SessionID: ms.id,
				Kind:      SessionEventTreeUpdated,
				Tree:      treeSync,
			})
		}
		if conflictsAfterRun(preStamp, sessLeaf, postStamp) && !ms.hasConflict {
			ms.hasConflict = true
			detectedConflict = true
			p := ms.reducer.AppendNotice(timeline.NoticeWarning, timeline.NoticeConflict, "检测到外部修改冲突", externalConflictMessage)
			sessEvents = append(sessEvents, SessionEvent{SessionID: ms.id, Kind: SessionEventPatch, Patch: &p})
		}
	}
	if opErr == nil {
		ms.lastActiveAt = ms.mgr.clock()
	}
	ms.armReminderLocked(0)
	st := ms.statusLocked()
	if detectedConflict {
		sessEvents = append(sessEvents, SessionEvent{
			SessionID: ms.id,
			Kind:      SessionEventConflict,
			Message:   externalConflictMessage,
		})
	}
	var globalEvents []GlobalEvent
	if opErr == nil || alwaysEmitStatus || detectedConflict {
		sessEvents = append(sessEvents, SessionEvent{SessionID: ms.id, Kind: SessionEventStatus, Status: &st})
		globalEvents = []GlobalEvent{{SessionID: ms.id, Status: &st, ListDirty: detectedConflict}}
	}
	shouldDispatch := ms.enqueueLocked(sessEvents, globalEvents)
	ms.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
}

func (ms *managedSession) markConflictAndClear(isIdleOp, compacting bool) {
	ms.mu.Lock()
	ms.hasConflict = true
	if isIdleOp {
		ms.opInFlight = false
		if compacting {
			ms.state = StateIdle
		}
	} else {
		ms.runInFlight = false
	}
	st := ms.statusLocked()
	shouldDispatch := ms.enqueueLocked(
		[]SessionEvent{
			{SessionID: ms.id, Kind: SessionEventConflict, Message: externalConflictMessage},
			{SessionID: ms.id, Kind: SessionEventStatus, Status: &st},
		},
		[]GlobalEvent{{SessionID: ms.id, Status: &st, ListDirty: true}},
	)
	ms.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
}

// enqueueLocked appends events to eventQ while ms.mu is held so enqueue order
// matches reducer/state mutation order atomically. It returns true when the
// caller owns flushing the queue.
func (ms *managedSession) enqueueLocked(sessEvents []SessionEvent, globalEvents []GlobalEvent) bool {
	if len(sessEvents) == 0 && len(globalEvents) == 0 {
		return false
	}
	for i := range sessEvents {
		ms.eventSeq++
		ev := sessEvents[i]
		ev.Epoch = ms.epoch
		ev.Seq = ms.eventSeq
		ms.eventQ = append(ms.eventQ, queuedEvent{session: &ev})
	}
	for i := range globalEvents {
		ev := globalEvents[i]
		ms.eventQ = append(ms.eventQ, queuedEvent{global: &ev})
	}
	if ms.dispatching {
		return false
	}
	ms.dispatching = true
	return true
}

func (ms *managedSession) flushEvents() {
	done := false
	defer func() {
		if !done {
			ms.mu.Lock()
			ms.dispatching = false
			ms.mu.Unlock()
		}
	}()
	for {
		ms.mu.Lock()
		if len(ms.eventQ) == 0 {
			ms.dispatching = false
			done = true
			ms.mu.Unlock()
			return
		}
		batch := ms.eventQ
		ms.eventQ = nil
		ms.mu.Unlock()

		for _, q := range batch {
			if q.session != nil {
				ms.mgr.emitSession(*q.session)
			}
			if q.global != nil {
				ms.mgr.emitGlobal(*q.global)
			}
		}
	}
}

func (ms *managedSession) touch(now time.Time) {
	ms.mu.Lock()
	ms.lastActiveAt = now
	ms.mu.Unlock()
}

func (ms *managedSession) statusLocked() SessionStatus {
	var operation uint64
	switch ms.state {
	case StateRunning, StateAwaitingApproval, StateCompacting:
		operation = ms.operationID
	}
	return SessionStatus{
		HasReminders:     ms.hasRemindersLocked(),
		ReminderWarning:  ms.reminders.warning,
		OperationID:      operation,
		SessionID:        ms.id,
		State:            ms.state,
		PendingApprovals: ms.broker.PendingCount(),
		HasConflict:      ms.hasConflict,
		Model:            ms.model,
		Provider:         ms.provider,
		ThinkingLevel:    ms.thinkingLevel,
		LastError:        ms.lastError,
	}
}

func (ms *managedSession) snapshot() *SessionSnapshot {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.snapshotLocked()
}

func (ms *managedSession) snapshotLocked() *SessionSnapshot {
	tl := ms.reducer.Snapshot()
	if tl.LeafID == "" {
		tl.LeafID = ms.leafID
	}
	return &SessionSnapshot{
		SessionID:     ms.id,
		Title:         ms.title,
		Cwd:           ms.cwd,
		CwdInfo:       ms.cwdInfo,
		Model:         ms.model,
		Provider:      ms.provider,
		ThinkingLevel: ms.thinkingLevel,
		Epoch:         ms.epoch,
		Seq:           ms.eventSeq,
		LeafID:        ms.leafID,
		Tree:          timeline.CloneTreeSnapshot(tl.Tree),
		Status:        ms.statusLocked(),
		Timeline:      tl,
	}
}

func (ms *managedSession) handle() sessionHandle {
	ms.mu.Lock()
	sess := ms.sess
	ms.mu.Unlock()
	return sess
}

func (ms *managedSession) isForceRefreshOrStale() bool {
	targetRev := ms.mgr.currentConfigRev()
	ms.mu.Lock()
	stale := ms.configRev != targetRev || ms.forceRefresh
	ms.mu.Unlock()
	return stale
}

// refreshHandleIfStale rebuilds the underlying SDK session handle at an idle
// exclusive boundary whenever SessionManager's config/catalog/credential
// revision has advanced or forceRefresh is set. It ALWAYS resolves target
// (provider, modelAlias, model) from the persisted session branch/header so a
// previous failed switch can never pair an old model's API key with a new leaf.
func (ms *managedSession) refreshHandleIfStale(ctx context.Context) error {
	targetRev := ms.mgr.currentConfigRev()
	ms.mu.Lock()
	curRev := ms.configRev
	force := ms.forceRefresh
	sess := ms.sess
	explicitRoot := ms.explicitRoot
	cachedProv := ms.provider
	cachedAlias := ms.modelAlias
	cachedModel := ms.model
	ms.mu.Unlock()
	if curRev == targetRev && !force {
		return nil
	}

	sessLeaf := sess.LeafID()
	targetProv, targetAlias, targetModel := cachedProv, cachedAlias, cachedModel
	if bProv, bAlias, bModel, err := ms.mgr.resolveBranchModelIdentity(ms.id, sessLeaf, explicitRoot); err == nil {
		targetProv, targetAlias, targetModel = bProv, bAlias, bModel
	}
	return ms.rebuildHandleForIdentity(ctx, targetRev, sessLeaf, explicitRoot, targetProv, targetAlias, targetModel, false)
}

func (ms *managedSession) rebuildHandleForIdentity(ctx context.Context, targetRev uint64, targetLeaf string, targetExplicitRoot bool, targetProvider, targetAlias, targetModel string, skipCred bool) error {
	ms.mu.Lock()
	cwd := ms.cwd
	ms.mu.Unlock()

	var (
		aOpts   []agent.Option
		credRef string
		err     error
	)
	if skipCred {
		aOpts = ms.mgr.buildAgentOptionsWithoutCred()
	} else {
		aOpts, credRef, err = ms.mgr.buildAgentOptionsForTarget(ctx, targetProvider, targetAlias, targetModel)
		if err != nil {
			return err
		}
	}
	if cwd != "" {
		aOpts = append(aOpts, agent.WithWorkingDir(cwd))
	}
	aOpts = append(aOpts, agent.WithApprovalHandler(ms.broker.Handler))

	mode := agent.SessionRemindersHostWakeup
	if ms.reminders.disabled {
		mode = agent.SessionRemindersDisabled
	}
	aOpts = append(aOpts, agent.WithSessionReminders(mode))
	newSess, err := ms.mgr.resumeHandleFunc(ctx, ms.mgr.store, ms.id, aOpts...)
	if err != nil {
		return err
	}
	if (targetExplicitRoot && targetLeaf == "") || (targetLeaf != "" && newSess.LeafID() != targetLeaf) {
		if err := newSess.SwitchLeaf(ctx, targetLeaf); err != nil {
			_ = newSess.Close()
			return err
		}
	}
	if targetExplicitRoot && targetLeaf == "" && newSess.LeafID() != "" {
		_ = newSess.Close()
		return fmt.Errorf("runner: failed to restore explicit empty root for session %s", ms.id)
	}
	newUnsub := newSess.Subscribe(ms.handleAgentEvent)

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		newUnsub()
		_ = newSess.Close()
		return agent.ErrSessionClosed
	}
	oldSess := ms.sess
	oldUnsub := ms.unsub
	ms.scheduledRoot = nil
	ms.sess = newSess
	ms.reminders.next = time.Time{}
	ms.reminders.warning = ""
	ms.unsub = newUnsub
	ms.leafID = targetLeaf
	ms.explicitRoot = targetExplicitRoot
	ms.configRev = targetRev
	ms.activeCredRef = credRef
	ms.modelAlias = targetAlias
	ms.forceRefresh = skipCred
	ms.mu.Unlock()

	if oldUnsub != nil {
		oldUnsub()
	}
	_ = oldSess.Close()
	return nil
}

func (ms *managedSession) closeHandle() error {
	ms.mu.Lock()
	unsub := ms.unsub
	ms.unsub = nil
	ms.stopReminderLocked()
	ms.reminders.queue = nil
	sess := ms.sess
	ms.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	return sess.Close()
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

func (m *SessionManager) loadConfigAndCatalog() (config.Config, bool, *config.Catalog) {
	var appCfg config.Config
	hasCfg := false
	if m.configStore != nil {
		if loaded, err := m.configStore.Load(); err == nil {
			appCfg = loaded.Config
			hasCfg = true
		}
	}
	return appCfg, hasCfg, m.currentCatalog()
}

func (m *SessionManager) resolveBranchModelIdentity(sessionID, sessLeaf string, explicitRoot bool) (provider, alias, model string, err error) {
	tr, getErr := m.store.Get(sessionID)
	if getErr != nil {
		return "", "", "", getErr
	}
	if explicitRoot && sessLeaf == "" {
		return tr.Header.Provider, tr.Header.ModelAlias, tr.Header.Model, nil
	}
	res, resErr := m.store.ResolveBranch(sessionID, sessLeaf)
	if resErr != nil {
		return "", "", "", resErr
	}
	prov := res.ActiveProvider
	if prov == "" {
		prov = tr.Header.Provider
	}
	mod := res.ActiveModel
	alias = res.ActiveModelAlias
	if mod == "" {
		mod = tr.Header.Model
		if alias == "" {
			alias = tr.Header.ModelAlias
		}
	}
	return prov, alias, mod, nil
}

func (m *SessionManager) precheckUniqueModelCredential(ctx context.Context, appCfg config.Config, cat *config.Catalog, rawModel string) error {
	target := strings.TrimSpace(rawModel)
	if target == "" {
		return nil
	}
	var matches []config.ModelEntry
	for _, e := range appCfg.Models {
		if strings.TrimSpace(e.ID) == target {
			matches = append(matches, e)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	entry := matches[0]
	credRef := m.lookupCredentialRef(appCfg, cat, entry.Provider, entry.ID, entry.ID)
	if credRef == "" {
		return nil
	}
	if _, _, err := m.creds.Resolve(ctx, credRef); err != nil {
		return fmt.Errorf("runner: resolve credential %q: %w", credRef, err)
	}
	return nil
}

func (m *SessionManager) lookupCredentialRef(appCfg config.Config, cat *config.Catalog, provider, alias, model string) string {
	prov := strings.TrimSpace(provider)
	trimmedAlias := strings.TrimSpace(alias)
	mod := strings.TrimSpace(model)

	lookupByID := func(id string) (config.ModelEntry, bool) {
		if id == "" {
			return config.ModelEntry{}, false
		}
		for _, entry := range appCfg.Models {
			if strings.TrimSpace(entry.ID) == id && (prov == "" || strings.EqualFold(strings.TrimSpace(entry.Provider), prov)) {
				return entry, true
			}
		}
		if cat != nil {
			if entry, ok := cat.Lookup(prov, id); ok {
				return entry, true
			}
		}
		// SDK infers the provider of an unqualified custom gateway on
		// creation. Preserve its credential on resume when no exact route exists.
		for _, entry := range appCfg.Models {
			if strings.TrimSpace(entry.ID) == id && strings.TrimSpace(entry.Provider) == "" {
				return entry, true
			}
		}
		return config.ModelEntry{}, false
	}

	var matched config.ModelEntry
	found := false
	// Prefer alias-specific entries over canonical model IDs (matching SDK resolveActiveModelEntryWithAlias).
	if trimmedAlias != "" && trimmedAlias != mod {
		matched, found = lookupByID(trimmedAlias)
	}
	if !found && mod != "" {
		matched, found = lookupByID(mod)
	}
	if found && strings.TrimSpace(matched.Credential) != "" {
		return strings.TrimSpace(matched.Credential)
	}
	effProv := prov
	if effProv == "" && found {
		effProv = strings.TrimSpace(matched.Provider)
	}
	// Do not guess a top-level credential when an alias target resolved to nothing.
	if !found && trimmedAlias != "" && trimmedAlias != mod {
		return ""
	}
	if topCred := strings.TrimSpace(appCfg.Credential); topCred != "" {
		topProv := strings.TrimSpace(appCfg.Provider)
		if topProv == "" || effProv == "" || strings.EqualFold(topProv, effProv) {
			return topCred
		}
	}
	return ""
}

func (m *SessionManager) resolveNamedCredential(ctx context.Context, appCfg config.Config, cat *config.Catalog, provider, alias, model string) (string, string, error) {
	if m.creds == nil {
		return "", "", nil
	}
	credRef := m.lookupCredentialRef(appCfg, cat, provider, alias, model)
	if credRef == "" {
		return "", "", nil
	}
	val, _, err := m.creds.Resolve(ctx, credRef)
	if err != nil {
		return credRef, "", fmt.Errorf("runner: resolve credential %q: %w", credRef, err)
	}
	return credRef, val, nil
}

func (m *SessionManager) buildAgentOptionsWithoutCred() []agent.Option {
	var opts []agent.Option
	opts = append(opts, agent.WithSessionStore(m.store), agent.WithSkills(), agent.WithMemory())

	appCfg, hasCfg, cat := m.loadConfigAndCatalog()
	if hasCfg || cat != nil {
		opts = append(opts, agent.WithConfig(appCfg, cat))
	}
	if m.trustMgr != nil {
		opts = append(opts, agent.WithTrustManager(m.trustMgr))
	}
	return opts
}

func (m *SessionManager) buildAgentOptionsForTarget(ctx context.Context, targetProvider, targetAlias, targetModel string) ([]agent.Option, string, error) {
	appCfg, hasCfg, cat := m.loadConfigAndCatalog()
	return m.buildAgentOptionsFromSnapshot(ctx, appCfg, hasCfg, cat, targetProvider, targetAlias, targetModel, true)
}

func (m *SessionManager) buildAgentOptionsFromSnapshot(ctx context.Context, appCfg config.Config, hasCfg bool, cat *config.Catalog, targetProvider, targetAlias, targetModel string, fallbackTopProvider bool) ([]agent.Option, string, error) {
	// Resolve the endpoint and credential from the same route. The SDK
	// otherwise checks unqualified app entries before exact catalog entries.
	if targetProvider != "" {
		for _, id := range []string{targetModel, targetAlias} {
			if id == "" {
				continue
			}
			var matching int
			var wildcard, exact bool
			for _, entry := range appCfg.Models {
				if strings.TrimSpace(entry.ID) != id {
					continue
				}
				matching++
				wildcard = wildcard || strings.TrimSpace(entry.Provider) == ""
				exact = exact || strings.EqualFold(strings.TrimSpace(entry.Provider), targetProvider)
			}
			if matching == 0 || exact {
				continue
			}
			if cat != nil {
				if entry, ok := cat.Lookup(targetProvider, id); ok {
					appCfg.Models = append([]config.ModelEntry{entry}, appCfg.Models...)
					continue
				}
			}
			if wildcard && matching != 1 {
				return nil, "", errors.New("runner: ambiguous gateway route")
			}
		}
	}
	var opts []agent.Option
	opts = append(opts, agent.WithSessionStore(m.store), agent.WithSkills(), agent.WithMemory())

	if hasCfg || cat != nil {
		opts = append(opts, agent.WithConfig(appCfg, cat))
	}
	if m.trustMgr != nil {
		opts = append(opts, agent.WithTrustManager(m.trustMgr))
	}

	effModel := strings.TrimSpace(targetModel)
	effAlias := strings.TrimSpace(targetAlias)
	if effModel == "" && effAlias == "" {
		effModel = strings.TrimSpace(appCfg.DefaultModelID())
	}
	effProv := strings.TrimSpace(targetProvider)
	if effProv == "" && fallbackTopProvider {
		effProv = strings.TrimSpace(appCfg.Provider)
	}
	credRef, apiKey, err := m.resolveNamedCredential(ctx, appCfg, cat, effProv, effAlias, effModel)
	if err != nil {
		return nil, credRef, err
	}
	if apiKey != "" {
		opts = append(opts, agent.WithAPIKey(apiKey))
	}
	return opts, credRef, nil
}

func (m *SessionManager) lookupImageLimits(provider, model string) config.ImageInputLimits {
	cat := m.currentCatalog()
	if cat == nil {
		return config.ImageInputLimits{}
	}
	if entry, ok := cat.Lookup(provider, model); ok && entry.ImageLimits != nil {
		return *entry.ImageLimits
	}
	return config.ImageInputLimits{}
}

func (m *SessionManager) lookupContextWindow(provider, model string) int {
	cat := m.currentCatalog()
	if cat == nil {
		return 0
	}
	entry, ok := cat.Lookup(provider, model)
	if !ok {
		return 0
	}
	win, err := entry.ContextWindow.ResolveContextWindow()
	if err != nil {
		return 0
	}
	return win
}

func (m *SessionManager) prepareContentParts(ctx context.Context, cwd, provider, model string, req *SendRequest, previous SendRequest) ([]agent.ContentPart, []timeline.ImageRef, error) {
	resolved, err := compose.Resolve(ctx, m.extensions, cwd, *req, previous)
	if err != nil {
		return nil, nil, err
	}
	*req = resolved
	limits := m.lookupImageLimits(provider, model)
	parts := make([]agent.ContentPart, 0, len(req.Images)+1)
	if req.Text != "" {
		parts = append(parts, agent.TextPart(req.Body()))
		for _, part := range req.TerminalParts {
			parts = append(parts, agent.TextPart(part))
		}
		if req.ReferenceHint != "" {
			parts = append(parts, agent.TextPart(req.ReferenceHint))
		}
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
	if ev.Epoch != 0 && ev.Kind != SessionEventDeleted {
		cur := m.sessions[ev.SessionID]
		if cur == nil {
			m.mu.RUnlock()
			return
		}
		cur.mu.Lock()
		curEpoch := cur.epoch
		cur.mu.Unlock()
		if curEpoch != ev.Epoch {
			m.mu.RUnlock()
			return
		}
	}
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
		safeInvokeSession(fn, ev)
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
		safeInvokeGlobal(fn, ev)
	}
}

func safeInvokeSession(fn func(SessionEvent), ev SessionEvent) {
	defer func() {
		_ = recover()
	}()
	fn(ev)
}

func safeInvokeGlobal(fn func(GlobalEvent), ev GlobalEvent) {
	defer func() {
		_ = recover()
	}()
	fn(ev)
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

// CancelAll signals shutdown without waiting for workers during system logout.
func (m *SessionManager) CancelAll() { m.baseCancel() }

type RunOutcome string

const (
	RunCompleted RunOutcome = "completed"
	RunFailed    RunOutcome = "failed"
	RunAborted   RunOutcome = "aborted"
)

func (ms *managedSession) beginResultLocked() {
	ms.reminders.busyClaim = false
	ms.reminders.runStart = ms.reducer.Len()
	ms.finishing = false
	ms.settledSeen = false
	ms.aborted = false
	ms.failed = false
	ms.runID = runSequence.Add(1)
	ms.operationID = ms.runID
}

func (ms *managedSession) resultLocked(err error) RunOutcome {
	switch {
	case ms.closed || ms.aborted || errors.Is(err, context.Canceled) || ms.mgr.baseCtx.Err() != nil:
		return RunAborted
	case ms.failed || ms.lastError != "" || err != nil:
		return RunFailed
	default:
		return RunCompleted
	}
}
