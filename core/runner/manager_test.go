package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

type fakeSession struct {
	claimHook       func()
	reminderMu      sync.Mutex
	fire            time.Time
	prompts         []string
	mu              sync.Mutex
	id              string
	cwd             string
	model           string
	provider        string
	thinking        string
	leafID          string
	store           session.Store
	trustMgr        *trust.Manager
	approvalHandler agent.ApprovalHandler

	closed     atomic.Bool
	abortCount atomic.Int32
	nextSubID  uint64
	subs       map[uint64]func(agent.Event)

	steerCount    int
	followUpCount int

	streamHook   func(ctx context.Context, fs *fakeSession, parts []agent.ContentPart) (string, error)
	compactHook  func(ctx context.Context, fs *fakeSession) (*agent.CompactionResult, error)
	switchHook   func(ctx context.Context, fs *fakeSession, entryID string, opts ...agent.SwitchLeafOption) error
	lastAbortCtx context.CancelFunc
}

func newFakeSession(id, cwd, model, provider, thinking string, store session.Store, trustMgr *trust.Manager, handler agent.ApprovalHandler) *fakeSession {
	return &fakeSession{
		id:              id,
		cwd:             cwd,
		model:           model,
		provider:        provider,
		thinking:        thinking,
		store:           store,
		trustMgr:        trustMgr,
		approvalHandler: handler,
		subs:            make(map[uint64]func(agent.Event)),
	}
}

func (f *fakeSession) ID() string         { return f.id }
func (f *fakeSession) WorkingDir() string { return f.cwd }
func (f *fakeSession) Model() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.model
}
func (f *fakeSession) Provider() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.provider
}
func (f *fakeSession) ThinkingLevel() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.thinking
}
func (f *fakeSession) LeafID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leafID
}

func (f *fakeSession) SwitchLeaf(ctx context.Context, entryID string, opts ...agent.SwitchLeafOption) error {
	f.mu.Lock()
	hook := f.switchHook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, f, entryID, opts...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if entryID != "" {
		res, err := f.store.ResolveBranch(f.id, entryID)
		if err != nil {
			return err
		}
		f.mu.Lock()
		f.leafID = entryID
		if res.ActiveModel != "" {
			f.model = res.ActiveModel
		}
		if res.ActiveProvider != "" {
			f.provider = res.ActiveProvider
		}
		if res.ActiveThinkingLevel != "" {
			f.thinking = res.ActiveThinkingLevel
		}
		f.mu.Unlock()
		return nil
	}
	tr, err := f.store.Get(f.id)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.leafID = ""
	if tr.Header.Model != "" {
		f.model = tr.Header.Model
	}
	if tr.Header.Provider != "" {
		f.provider = tr.Header.Provider
	}
	if tr.Header.ThinkingLevel != "" {
		f.thinking = tr.Header.ThinkingLevel
	}
	f.mu.Unlock()
	return nil
}

func (f *fakeSession) Subscribe(fn func(agent.Event)) func() {
	f.mu.Lock()
	f.nextSubID++
	id := f.nextSubID
	f.subs[id] = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.subs, id)
		f.mu.Unlock()
	}
}

func (f *fakeSession) emit(ev agent.Event) {
	f.mu.Lock()
	fns := make([]func(agent.Event), 0, len(f.subs))
	for _, fn := range f.subs {
		fns = append(fns, fn)
	}
	f.mu.Unlock()
	for _, fn := range fns {
		fn(ev)
	}
}

func (f *fakeSession) appendEntry(e session.Entry) error {
	f.mu.Lock()
	if e.ParentID == "" {
		e.ParentID = f.leafID
	}
	f.mu.Unlock()
	appended, err := f.store.Append(f.id, e)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.leafID = appended[len(appended)-1].ID
	f.mu.Unlock()
	return nil
}

func (f *fakeSession) StreamContent(ctx context.Context, parts []agent.ContentPart, _ func(agent.Event)) (string, error) {
	runCtx, cancel := context.WithCancel(ctx)
	f.mu.Lock()
	f.lastAbortCtx = cancel
	hook := f.streamHook
	f.mu.Unlock()
	defer cancel()

	if hook != nil {
		return hook(runCtx, f, parts)
	}

	f.emit(agent.AgentStartEvent{SessionID: f.id})
	f.emit(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "ok"})
	f.emit(agent.MessageEndEvent{TurnID: "t1", MessageID: "m1", Text: "ok"})
	_ = f.appendEntry(session.Entry{
		ID:        fmt.Sprintf("%s-u-%d", f.id, time.Now().UnixNano()),
		Timestamp: time.Now().UTC(),
		Type:      session.EntryTypeMessage,
		Message:   &session.Message{Role: session.RoleAssistant, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "ok"}}},
	})
	f.emit(agent.AgentSettledEvent{TurnCount: 1, Reason: "completed", FinalText: "ok"})
	return "ok", nil
}

func (f *fakeSession) SteerContent(_ context.Context, _ []agent.ContentPart) error {
	f.mu.Lock()
	f.steerCount++
	sc, fc := f.steerCount, f.followUpCount
	f.mu.Unlock()
	f.emit(agent.QueueUpdateEvent{Kind: "steer", Action: "enqueued", SteerCount: sc, FollowUpCount: fc})
	return nil
}

func (f *fakeSession) FollowUpContent(_ context.Context, _ []agent.ContentPart) error {
	f.mu.Lock()
	f.followUpCount++
	sc, fc := f.steerCount, f.followUpCount
	f.mu.Unlock()
	f.emit(agent.QueueUpdateEvent{Kind: "follow_up", Action: "enqueued", SteerCount: sc, FollowUpCount: fc})
	return nil
}

func (f *fakeSession) Abort() {
	f.abortCount.Add(1)
	f.mu.Lock()
	cancel := f.lastAbortCtx
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (f *fakeSession) SetModel(model string, opts ...agent.SetModelOption) error {
	_ = opts
	f.mu.Lock()
	f.model = model
	f.mu.Unlock()
	return f.appendEntry(session.Entry{
		ID:          fmt.Sprintf("%s-mc-%d", f.id, time.Now().UnixNano()),
		Timestamp:   time.Now().UTC(),
		Type:        session.EntryTypeModelChange,
		ModelChange: &session.ModelChangeData{Model: model, Provider: f.provider},
	})
}

func (f *fakeSession) SetThinkingLevel(level string) error {
	f.mu.Lock()
	f.thinking = level
	f.mu.Unlock()
	return f.appendEntry(session.Entry{
		ID:                  fmt.Sprintf("%s-tc-%d", f.id, time.Now().UnixNano()),
		Timestamp:           time.Now().UTC(),
		Type:                session.EntryTypeThinkingLevelChange,
		ThinkingLevelChange: &session.ThinkingLevelChangeData{Level: level},
	})
}

func (f *fakeSession) Compact(ctx context.Context, _ ...agent.CompactOption) (*agent.CompactionResult, error) {
	if f.compactHook != nil {
		return f.compactHook(ctx, f)
	}
	if err := f.appendEntry(session.Entry{
		ID:         fmt.Sprintf("%s-cp-%d", f.id, time.Now().UnixNano()),
		Timestamp:  time.Now().UTC(),
		Type:       session.EntryTypeCompaction,
		Compaction: &session.CompactionData{Summary: "compacted", TokensBefore: 1000},
	}); err != nil {
		return nil, err
	}
	return &agent.CompactionResult{Summary: "compacted", TokensBefore: 1000, TokensAfter: 200}, nil
}

func (f *fakeSession) Close() error {
	f.closed.Store(true)
	return nil
}

func newTestManager(
	t *testing.T,
	store session.Store,
	trustMgr *trust.Manager,
	clock func() time.Time,
	onNew func(*fakeSession),
) *SessionManager {
	t.Helper()
	var seq atomic.Int32
	m, err := NewManager(Options{
		SessionStore: store,
		TrustManager: trustMgr,
		IdleTTL:      10 * time.Minute,
		ReapInterval: time.Hour,
		Clock:        clock,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = m.Close(ctx)
	})

	m.newHandleFunc = func(opts ...agent.Option) (sessionHandle, error) {
		id := fmt.Sprintf("sess-%d", seq.Add(1))
		cwd := t.TempDir()
		_, err := store.Create(session.Header{
			Version:       session.SchemaVersion,
			ID:            id,
			Cwd:           cwd,
			Model:         "gpt-5",
			Provider:      "openai",
			ThinkingLevel: "medium",
			CreatedAt:     time.Now().UTC(),
			UpdatedAt:     time.Now().UTC(),
		})
		if err != nil {
			return nil, err
		}
		fs := newFakeSession(id, cwd, "gpt-5", "openai", "medium", store, trustMgr, nil)
		if onNew != nil {
			onNew(fs)
		}
		return fs, nil
	}
	m.resumeHandleFunc = func(_ context.Context, s session.Store, id string, _ ...agent.Option) (sessionHandle, error) {
		tr, err := s.Get(id)
		if err != nil {
			return nil, err
		}
		res, err := s.ResolveBranch(id, "")
		if err != nil {
			return nil, err
		}
		fs := newFakeSession(id, tr.Header.Cwd, res.ActiveModel, res.ActiveProvider, res.ActiveThinkingLevel, s, trustMgr, nil)
		fs.leafID = res.LeafID
		if onNew != nil {
			onNew(fs)
		}
		return fs, nil
	}
	return m
}

func waitForStatus(t *testing.T, ch <-chan SessionStatus, want RunState) SessionStatus {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case st := <-ch:
			if st.State == want {
				return st
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for status %s", want)
		}
	}
}

func TestMultiProjectConcurrencyIsolation(t *testing.T) {
	store := session.NewMemoryStore()
	trustMgr := trust.NewMemoryManager()
	dir1 := t.TempDir()
	dir2 := t.TempDir()

	var mu sync.Mutex
	fakes := map[string]*fakeSession{}
	m := newTestManager(t, store, trustMgr, time.Now, func(fs *fakeSession) {
		mu.Lock()
		fakes[fs.id] = fs
		mu.Unlock()
	})
	m.newHandleFunc = func(opts ...agent.Option) (sessionHandle, error) {
		mu.Lock()
		idx := len(fakes) + 1
		mu.Unlock()
		id := fmt.Sprintf("proj-%d", idx)
		cwd := dir1
		if idx == 2 {
			cwd = dir2
		}
		_, err := store.Create(session.Header{Version: session.SchemaVersion, ID: id, Cwd: cwd, Model: "gpt-5"})
		if err != nil {
			return nil, err
		}
		release := make(chan struct{})
		fs := newFakeSession(id, cwd, "gpt-5", "openai", "medium", store, trustMgr, nil)
		fs.streamHook = func(ctx context.Context, s *fakeSession, _ []agent.ContentPart) (string, error) {
			s.emit(agent.AgentStartEvent{SessionID: s.id})
			s.emit(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "from-" + s.id})
			<-release
			s.emit(agent.MessageEndEvent{TurnID: "t1", MessageID: "m1", Text: "from-" + s.id})
			s.emit(agent.AgentSettledEvent{TurnCount: 1, Reason: "completed"})
			return "from-" + s.id, nil
		}
		mu.Lock()
		fakes[id] = fs
		mu.Unlock()
		go func() {
			time.Sleep(30 * time.Millisecond)
			close(release)
		}()
		return fs, nil
	}

	s1, err := m.CreateSession(context.Background(), CreateOptions{Cwd: dir1})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := m.CreateSession(context.Background(), CreateOptions{Cwd: dir2})
	if err != nil {
		t.Fatal(err)
	}

	ch1 := make(chan SessionStatus, 16)
	ch2 := make(chan SessionStatus, 16)
	m.Subscribe(s1.SessionID, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			ch1 <- *ev.Status
		}
	})
	m.Subscribe(s2.SessionID, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			ch2 <- *ev.Status
		}
	})

	if err := m.Send(context.Background(), s1.SessionID, SendRequest{Text: "task1"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Send(context.Background(), s2.SessionID, SendRequest{Text: "task2"}); err != nil {
		t.Fatal(err)
	}

	waitForStatus(t, ch1, StateIdle)
	waitForStatus(t, ch2, StateIdle)

	snap1, _ := m.Snapshot(s1.SessionID)
	snap2, _ := m.Snapshot(s2.SessionID)
	if snap1.Cwd != dir1 || snap2.Cwd != dir2 {
		t.Fatalf("cwd mismatch: %s vs %s", snap1.Cwd, snap2.Cwd)
	}
	if got := snap1.Timeline.Items[1].Assistant.Text; got != "from-"+s1.SessionID {
		t.Fatalf("timeline 1 contaminated: %q", got)
	}
	if got := snap2.Timeline.Items[1].Assistant.Text; got != "from-"+s2.SessionID {
		t.Fatalf("timeline 2 contaminated: %q", got)
	}
}

func TestSingleSessionMutexAndSteerFollowUp(t *testing.T) {
	store := session.NewMemoryStore()
	started := make(chan struct{})
	release := make(chan struct{})

	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(fs *fakeSession) {
		fs.streamHook = func(ctx context.Context, s *fakeSession, _ []agent.ContentPart) (string, error) {
			s.emit(agent.AgentStartEvent{SessionID: s.id})
			close(started)
			<-release
			s.emit(agent.AgentSettledEvent{TurnCount: 1, Reason: "completed"})
			return "", nil
		}
	})

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID

	// Idle Steer / FollowUp fail with ErrSessionIdle
	if err := m.Steer(context.Background(), sid, SendRequest{Text: "s"}); !errors.Is(err, agent.ErrSessionIdle) {
		t.Fatalf("expected ErrSessionIdle for idle Steer, got %v", err)
	}
	if err := m.FollowUp(context.Background(), sid, SendRequest{Text: "f"}); !errors.Is(err, agent.ErrSessionIdle) {
		t.Fatalf("expected ErrSessionIdle for idle FollowUp, got %v", err)
	}

	stCh := make(chan SessionStatus, 16)
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			stCh <- *ev.Status
		}
	})

	if err := m.Send(context.Background(), sid, SendRequest{Text: "run"}); err != nil {
		t.Fatal(err)
	}
	<-started

	// Running state rejects mutating idle operations
	if err := m.Send(context.Background(), sid, SendRequest{Text: "dup"}); !errors.Is(err, agent.ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy for concurrent Send, got %v", err)
	}
	if err := m.SetModel(context.Background(), sid, "other"); !errors.Is(err, agent.ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy for SetModel, got %v", err)
	}
	if err := m.SetThinkingLevel(context.Background(), sid, "high"); !errors.Is(err, agent.ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy for SetThinkingLevel, got %v", err)
	}
	if _, err := m.Compact(context.Background(), sid, ""); !errors.Is(err, agent.ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy for Compact, got %v", err)
	}
	if _, err := m.ReloadSession(context.Background(), sid); !errors.Is(err, agent.ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy for ReloadSession, got %v", err)
	}
	if err := m.DeleteSession(context.Background(), sid); !errors.Is(err, agent.ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy for DeleteSession, got %v", err)
	}

	// Running Steer and FollowUp succeed
	if err := m.Steer(context.Background(), sid, SendRequest{Text: "steer msg"}); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if err := m.FollowUp(context.Background(), sid, SendRequest{Text: "follow msg"}); err != nil {
		t.Fatalf("FollowUp: %v", err)
	}

	afterQueue, _ := m.Snapshot(sid)
	if afterQueue.Timeline.Queue.SteerCount != 1 || afterQueue.Timeline.Queue.FollowUpCount != 1 {
		t.Fatalf("expected queue counts 1/1, got %+v", afterQueue.Timeline.Queue)
	}

	close(release)
	waitForStatus(t, stCh, StateIdle)
}

func TestApprovalScopesIdempotencyAndAbort(t *testing.T) {
	store := session.NewMemoryStore()
	trustMgr := trust.NewMemoryManager()

	var curBroker *approvalBroker
	m := newTestManager(t, store, trustMgr, time.Now, nil)

	decCh := make(chan agent.ApprovalDecision, 1)
	aprErrCh := make(chan error, 1)

	var createdID string
	m.newHandleFunc = func(opts ...agent.Option) (sessionHandle, error) {
		id := "apr-sess"
		if createdID != "" {
			id = "apr-sess-2"
		}
		createdID = id
		cwd := t.TempDir()
		_, err := store.Create(session.Header{Version: session.SchemaVersion, ID: id, Cwd: cwd, Model: "gpt-5"})
		if err != nil {
			return nil, err
		}
		fs := newFakeSession(id, cwd, "gpt-5", "openai", "medium", store, trustMgr, nil)
		fs.streamHook = func(ctx context.Context, s *fakeSession, _ []agent.ContentPart) (string, error) {
			s.emit(agent.AgentStartEvent{SessionID: s.id})
			req := agent.ApprovalRequest{
				ID:         "apr-1",
				ToolCallID: "tc-1",
				ToolName:   "bash",
				Summary:    "echo hi",
				Arguments:  json.RawMessage(`{"command":"echo hi"}`),
				WorkingDir: s.cwd,
			}
			s.emit(agent.ApprovalRequiredEvent{
				ApprovalID: req.ID,
				ToolCallID: req.ToolCallID,
				ToolName:   req.ToolName,
				Summary:    req.Summary,
				Arguments:  req.Arguments,
				WorkingDir: req.WorkingDir,
			})
			dec, err := curBroker.Handler(ctx, req)
			if err != nil {
				aprErrCh <- err
				s.emit(agent.ApprovalResolvedEvent{ApprovalID: req.ID, ToolCallID: req.ToolCallID, ToolName: req.ToolName, Allowed: false, Reason: "aborted"})
				s.emit(agent.AgentSettledEvent{TurnCount: 1, Reason: "aborted"})
				return "", err
			}
			if dec.Allow && dec.Scope == agent.ApprovalScopeDirectory {
				_ = s.trustMgr.SetDecision(s.cwd, trust.Trusted)
			}
			decCh <- dec
			s.emit(agent.ApprovalResolvedEvent{ApprovalID: req.ID, ToolCallID: req.ToolCallID, ToolName: req.ToolName, Allowed: dec.Allow, Scope: dec.Scope, Reason: dec.Reason})
			s.emit(agent.AgentSettledEvent{TurnCount: 1, Reason: "completed"})
			return "ok", nil
		}
		return fs, nil
	}

	s1, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	trustChanged := make(chan string, 2)
	defer m.SubscribeGlobal(func(ev GlobalEvent) {
		if ev.DirectoryTrustChanged {
			trustChanged <- ev.SessionID
		}
	})()
	curBroker = m.getSession(s1.SessionID).broker

	stCh := make(chan SessionStatus, 16)
	m.Subscribe(s1.SessionID, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			stCh <- *ev.Status
		}
	})

	if err := m.Send(context.Background(), s1.SessionID, SendRequest{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, stCh, StateAwaitingApproval)

	// Double-resolve must be idempotent: first succeeds, second returns ErrApprovalNotFound.
	if err := m.ResolveApproval(s1.SessionID, "apr-1", agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeDirectory}); err != nil {
		t.Fatalf("first ResolveApproval failed: %v", err)
	}
	if err := m.ResolveApproval(s1.SessionID, "apr-1", agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeOnce}); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("expected ErrApprovalNotFound on duplicate resolve, got %v", err)
	}

	waitForStatus(t, stCh, StateIdle)
	gotDec := <-decCh
	if !gotDec.Allow || gotDec.Scope != agent.ApprovalScopeDirectory {
		t.Fatalf("unexpected approval decision: %+v", gotDec)
	}
	if !trustMgr.IsTrusted(s1.Cwd) {
		t.Fatalf("expected trust manager to persist directory trust for %s", s1.Cwd)
	}

	select {
	case id := <-trustChanged:
		if id != s1.SessionID {
			t.Fatal("wrong trust event", id)
		}
	case <-time.After(time.Second):
		t.Fatal("missing directory trust change")
	}

	// Abort cancels pending approval
	s2, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	curBroker = m.getSession(s2.SessionID).broker
	stCh2 := make(chan SessionStatus, 16)
	m.Subscribe(s2.SessionID, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			stCh2 <- *ev.Status
		}
	})
	if err := m.Send(context.Background(), s2.SessionID, SendRequest{Text: "go2"}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, stCh2, StateAwaitingApproval)
	if err := m.Abort(s2.SessionID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-aprErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from aborted approval, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for approval abort")
	}
	waitForStatus(t, stCh2, StateIdle)
}

func TestExternalConflictDetectionAndIdleOpsNoFalsePositive(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID

	stCh := make(chan SessionStatus, 32)
	conflictCh := make(chan string, 4)
	reloadedCh := make(chan *SessionSnapshot, 4)
	m.Subscribe(sid, func(ev SessionEvent) {
		switch ev.Kind {
		case SessionEventStatus:
			if ev.Status != nil {
				stCh <- *ev.Status
			}
		case SessionEventConflict:
			conflictCh <- ev.Message
		case SessionEventReloaded:
			reloadedCh <- ev.Snapshot
		}
	})

	// Idle ops (SetModel, SetThinkingLevel, Compact) must NOT trigger false conflict on Send.
	if err := m.SetModel(context.Background(), sid, "claude-opus"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetThinkingLevel(context.Background(), sid, "high"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Compact(context.Background(), sid, "focus"); err != nil {
		t.Fatal(err)
	}
	// Drain idle statuses emitted by SetModel / SetThinkingLevel / Compact.
	for {
		select {
		case <-stCh:
		default:
			goto drained
		}
	}
drained:
	if err := m.Send(context.Background(), sid, SendRequest{Text: "first prompt"}); err != nil {
		t.Fatalf("expected no false conflict after idle ops, got %v", err)
	}
	waitForStatus(t, stCh, StateIdle)

	// Simulate external CLI append.
	tr, _ := store.Get(sid)
	if _, err := store.Append(sid, session.Entry{
		ID:        "cli-ext-1",
		ParentID:  tr.LeafID,
		Timestamp: time.Now().UTC(),
		Type:      session.EntryTypeMessage,
		Message:   &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "from cli"}}},
	}); err != nil {
		t.Fatal(err)
	}

	err = m.Send(context.Background(), sid, SendRequest{Text: "second prompt"})
	if !errors.Is(err, ErrExternalConflict) {
		t.Fatalf("expected ErrExternalConflict, got %v", err)
	}
	select {
	case msg := <-conflictCh:
		if msg == "" {
			t.Fatal("expected non-empty conflict message")
		}
	case <-time.After(time.Second):
		t.Fatal("expected SessionEventConflict")
	}

	// Reload clears conflict and replays external entry.
	reloaded, err := m.ReloadSession(context.Background(), sid)
	if err != nil {
		t.Fatalf("ReloadSession: %v", err)
	}
	if reloaded.Status.HasConflict {
		t.Fatal("expected conflict cleared after reload")
	}
	select {
	case <-reloadedCh:
	case <-time.After(time.Second):
		t.Fatal("expected SessionEventReloaded")
	}

	if err := m.Send(context.Background(), sid, SendRequest{Text: "after reload"}); err != nil {
		t.Fatalf("expected Send to succeed after reload, got %v", err)
	}
	waitForStatus(t, stCh, StateIdle)
}

func TestPostRunExternalConflictDetection(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(fs *fakeSession) {
		fs.streamHook = func(ctx context.Context, s *fakeSession, _ []agent.ContentPart) (string, error) {
			s.emit(agent.AgentStartEvent{SessionID: s.id})
			// External write arrives mid-run on the store without updating s.leafID.
			tr, _ := store.Get(s.id)
			_, _ = store.Append(s.id, session.Entry{
				ID:        "mid-run-cli",
				ParentID:  tr.LeafID,
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "cli"}}},
			})
			s.emit(agent.AgentSettledEvent{TurnCount: 1, Reason: "completed"})
			return "ok", nil
		}
	})

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID
	stCh := make(chan SessionStatus, 16)
	conflictCh := make(chan string, 4)
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			stCh <- *ev.Status
		}
		if ev.Kind == SessionEventConflict {
			conflictCh <- ev.Message
		}
	})

	if err := m.Send(context.Background(), sid, SendRequest{Text: "run"}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, stCh, StateIdle)

	select {
	case <-conflictCh:
	case <-time.After(time.Second):
		t.Fatal("expected post-run conflict event")
	}
}

func TestIdleTTLReaperPreservesPinnedAndRunning(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	store := session.NewMemoryStore()
	fakes := map[string]*fakeSession{}
	var fakesMu sync.Mutex
	started := make(chan struct{})
	release := make(chan struct{})

	m := newTestManager(t, store, trust.NewMemoryManager(), clock, func(fs *fakeSession) {
		fakesMu.Lock()
		fakes[fs.id] = fs
		fakesMu.Unlock()
	})

	sIdle, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sPinned, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sRunning, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	m.PinSession("first", sPinned.SessionID)
	m.PinSession("second", sIdle.SessionID)
	m.UnpinOwner("second")
	fakes[sRunning.SessionID].streamHook = func(ctx context.Context, s *fakeSession, _ []agent.ContentPart) (string, error) {
		s.emit(agent.AgentStartEvent{SessionID: s.id})
		close(started)
		<-release
		s.emit(agent.AgentSettledEvent{TurnCount: 1, Reason: "completed"})
		return "ok", nil
	}

	subCalled := atomic.Bool{}
	m.Subscribe(sIdle.SessionID, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus {
			subCalled.Store(true)
		}
	})

	stRunCh := make(chan SessionStatus, 16)
	m.Subscribe(sRunning.SessionID, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			stRunCh <- *ev.Status
		}
	})

	if err := m.Send(context.Background(), sRunning.SessionID, SendRequest{Text: "long"}); err != nil {
		t.Fatal(err)
	}
	<-started

	advance(11 * time.Minute)
	reaped := m.reapOnce()
	if reaped != 1 {
		t.Fatalf("expected exactly 1 idle unpinned session reaped, got %d", reaped)
	}
	if !fakes[sIdle.SessionID].closed.Load() {
		t.Fatal("expected idle session handle closed")
	}
	if fakes[sPinned.SessionID].closed.Load() {
		t.Fatal("pinned session must not be reaped")
	}
	if fakes[sRunning.SessionID].closed.Load() {
		t.Fatal("running session must not be reaped")
	}
	if _, err := m.Snapshot(sIdle.SessionID); !errors.Is(err, ErrSessionNotOpen) {
		t.Fatalf("expected ErrSessionNotOpen after reap, got %v", err)
	}

	if exists, err := m.SessionStored(sIdle.SessionID); err != nil || !exists {
		t.Fatalf("reaping invalidated result notification: %v", err)
	}
	// Reopening restores session and subscribers remain active.
	if _, err := m.OpenSession(context.Background(), sIdle.SessionID, OpenOptions{}); err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	if err := m.SetThinkingLevel(context.Background(), sIdle.SessionID, "low"); err != nil {
		t.Fatal(err)
	}
	if !subCalled.Load() {
		t.Fatal("expected subscriber preserved across reap and reopen")
	}

	close(release)
	waitForStatus(t, stRunCh, StateIdle)
}

func TestRealSDKSmoke(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("OPENAI_API_KEY", "test-key")

	store := session.NewMemoryStore()
	trustMgr := trust.NewMemoryManager()
	cfgStore := config.NewMemoryStore(config.Config{Model: "gpt-4o-mini"})
	catalog := config.NewCatalog(nil)

	m, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      catalog,
		TrustManager: trustMgr,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	projDir := t.TempDir()
	snap, err := m.CreateSession(context.Background(), CreateOptions{
		Cwd:           projDir,
		Model:         "gpt-4o-mini",
		ThinkingLevel: "low",
		Title:         "Smoke",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if snap.Title != "Smoke" || snap.ThinkingLevel != "low" {
		t.Fatalf("unexpected snap: %+v", snap)
	}
	if err := m.SetThinkingLevel(context.Background(), snap.SessionID, "medium"); err != nil {
		t.Fatalf("SetThinkingLevel: %v", err)
	}
	reloaded, err := m.ReloadSession(context.Background(), snap.SessionID)
	if err != nil {
		t.Fatalf("ReloadSession: %v", err)
	}
	if reloaded.ThinkingLevel != "medium" {
		t.Fatalf("expected thinking level persisted across reload, got %q", reloaded.ThinkingLevel)
	}

	// Missing directory returns *session.MissingCwdError
	missingDir := filepath.Join(t.TempDir(), "removed")
	if err := os.MkdirAll(missingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sMiss, err := m.CreateSession(context.Background(), CreateOptions{Cwd: missingDir, Model: "gpt-4o-mini"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteSession(context.Background(), sMiss.SessionID); err != nil {
		t.Fatal(err)
	}
	// Create a session directly in store pointing at removed dir
	hdr, err := store.Create(session.Header{Version: session.SchemaVersion, ID: "miss-1", Cwd: missingDir, Model: "gpt-4o-mini"})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(missingDir)
	_, err = m.OpenSession(context.Background(), hdr.ID, OpenOptions{MissingCwdPolicy: session.MissingCwdFail})
	var missErr *session.MissingCwdError
	if !errors.As(err, &missErr) {
		t.Fatalf("expected MissingCwdError, got %v", err)
	}
}

func TestAbortImmediatelyInRunningCallbackCancelsLaunch(t *testing.T) {
	store := session.NewMemoryStore()
	streamEntered := make(chan struct{}, 1)
	streamCtxErr := make(chan error, 1)
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(fs *fakeSession) {
		fs.streamHook = func(ctx context.Context, _ *fakeSession, _ []agent.ContentPart) (string, error) {
			select {
			case streamEntered <- struct{}{}:
			default:
			}
			// Wait deterministically for cancellation whether Abort fired before or after entering StreamContent.
			select {
			case <-ctx.Done():
				streamCtxErr <- ctx.Err()
				return "", ctx.Err()
			case <-time.After(2 * time.Second):
				return "should have been canceled", nil
			}
		}
	})

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID

	idleCh := make(chan SessionStatus, 8)
	abortedOnce := atomic.Bool{}
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil {
			if ev.Status.State == StateRunning && abortedOnce.CompareAndSwap(false, true) {
				_ = m.Abort(sid)
			}
			if ev.Status.State == StateIdle {
				idleCh <- *ev.Status
			}
		}
	})

	if err := m.Send(context.Background(), sid, SendRequest{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, idleCh, StateIdle)

	select {
	case <-streamEntered:
		// If the goroutine entered StreamContent before Abort fired, it must have observed context.Canceled.
		select {
		case err := <-streamCtxErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled from aborted StreamContent, got %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("StreamContent entered but did not observe cancellation")
		}
	default:
		// StreamContent was skipped entirely before launch.
	}

	finalSnap, err := m.Snapshot(sid)
	if err != nil {
		t.Fatal(err)
	}
	sawAbort := false
	for _, it := range finalSnap.Timeline.Items {
		if it.Kind == timeline.ItemNotice && it.Notice != nil && it.Notice.Kind == timeline.NoticeAbort {
			sawAbort = true
		}
	}
	if !sawAbort {
		t.Fatalf("expected NoticeAbort after immediate Abort, got items=%+v", finalSnap.Timeline.Items)
	}
}

func TestReloadInitialEventPrecedesConcurrentSend(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID

	var mu sync.Mutex
	var kinds []string
	reloadSeen := make(chan struct{}, 1)
	m.Subscribe(sid, func(ev SessionEvent) {
		mu.Lock()
		switch ev.Kind {
		case SessionEventReloaded:
			kinds = append(kinds, "reloaded")
			select {
			case reloadSeen <- struct{}{}:
			default:
			}
		case SessionEventPatch:
			if ev.Patch != nil && ev.Patch.Item != nil && ev.Patch.Item.Kind == timeline.ItemUser {
				kinds = append(kinds, "user")
			}
		case SessionEventStatus:
			if ev.Status != nil {
				kinds = append(kinds, "status:"+string(ev.Status.State))
			}
		}
		mu.Unlock()
	})

	resumeEntered := make(chan struct{})
	origResume := m.resumeHandleFunc
	m.resumeHandleFunc = func(ctx context.Context, s session.Store, id string, opts ...agent.Option) (sessionHandle, error) {
		close(resumeEntered)
		return origResume(ctx, s, id, opts...)
	}

	// Start Send only after ReloadSession has detached the old handle so it
	// deterministically races with publishing the reloaded handle.
	reloadDone := make(chan error, 1)
	sendDone := make(chan struct{})
	go func() {
		_, err := m.ReloadSession(context.Background(), sid)
		reloadDone <- err
	}()
	go func() {
		defer close(sendDone)
		<-resumeEntered
		for range 50 {
			if err := m.Send(context.Background(), sid, SendRequest{Text: "race"}); err == nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()

	if err := <-reloadDone; err != nil {
		t.Fatalf("ReloadSession: %v", err)
	}
	<-sendDone
	<-reloadSeen

	// Wait for session to settle back to idle before inspecting order.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st := m.ActiveStatuses()[sid]; st.State == StateIdle {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(kinds) < 2 || kinds[0] != "reloaded" || kinds[1] != "status:idle" {
		t.Fatalf("expected Reloaded + status:idle before any concurrent Send events, got %v", kinds)
	}
}

func TestIdleWriteOpsDetectExternalConflict(t *testing.T) {
	for _, opName := range []string{"SetModel", "SetThinkingLevel", "Compact"} {
		t.Run(opName, func(t *testing.T) {
			store := session.NewMemoryStore()
			m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

			snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			sid := snap.SessionID

			// External CLI appends entry before the idle write op.
			tr, _ := store.Get(sid)
			if _, err := store.Append(sid, session.Entry{
				ID:        "cli-before-" + opName,
				ParentID:  tr.LeafID,
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "cli"}}},
			}); err != nil {
				t.Fatal(err)
			}

			switch opName {
			case "SetModel":
				err = m.SetModel(context.Background(), sid, "claude-opus")
			case "SetThinkingLevel":
				err = m.SetThinkingLevel(context.Background(), sid, "high")
			case "Compact":
				_, err = m.Compact(context.Background(), sid, "")
			}
			if !errors.Is(err, ErrExternalConflict) {
				t.Fatalf("%s: expected ErrExternalConflict, got %v", opName, err)
			}
			if err := m.Send(context.Background(), sid, SendRequest{Text: "after"}); !errors.Is(err, ErrExternalConflict) {
				t.Fatalf("Send after conflicted %s: expected ErrExternalConflict, got %v", opName, err)
			}
		})
	}
}

func TestSubscribeBeforePublishAndCloseRace(t *testing.T) {
	store := session.NewMemoryStore()
	subEntered := make(chan struct{})
	releaseSub := make(chan struct{})

	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)
	m.newHandleFunc = func(opts ...agent.Option) (sessionHandle, error) {
		id := "sub-race"
		cwd := t.TempDir()
		_, err := store.Create(session.Header{Version: session.SchemaVersion, ID: id, Cwd: cwd, Model: "gpt-5"})
		if err != nil {
			return nil, err
		}
		return &blockingSubscribeFake{
			fakeSession: newFakeSession(id, cwd, "gpt-5", "openai", "medium", store, trust.NewMemoryManager(), nil),
			onSub: func() {
				close(subEntered)
				<-releaseSub
			},
		}, nil
	}

	createDone := make(chan error, 1)
	go func() {
		_, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
		createDone <- err
	}()

	<-subEntered
	// While Subscribe is still running, session must NOT be visible in m.sessions.
	if st := m.ActiveStatuses(); len(st) != 0 {
		t.Fatalf("session published before Subscribe completed: %+v", st)
	}
	if err := m.Send(context.Background(), "sub-race", SendRequest{Text: "early"}); !errors.Is(err, ErrSessionNotOpen) {
		t.Fatalf("expected ErrSessionNotOpen before Subscribe finished, got %v", err)
	}

	// Close while CreateSession is still subscribing; CreateSession must close the candidate cleanly.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- m.Close(context.Background())
	}()
	time.Sleep(20 * time.Millisecond)
	close(releaseSub)

	if err := <-createDone; !errors.Is(err, agent.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed when Close wins, got %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
}

type blockingSubscribeFake struct {
	*fakeSession
	onSub func()
}

func (b *blockingSubscribeFake) Subscribe(fn func(agent.Event)) func() {
	if b.onSub != nil {
		b.onSub()
	}
	return b.fakeSession.Subscribe(fn)
}

func TestDeleteMutuallyExcludedWithConcurrentOpen(t *testing.T) {
	store := session.NewMemoryStore()
	hdr, err := store.Create(session.Header{Version: session.SchemaVersion, ID: "del-race", Cwd: t.TempDir(), Model: "gpt-5"})
	if err != nil {
		t.Fatal(err)
	}

	resumeEntered := make(chan struct{})
	releaseResume := make(chan struct{})

	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)
	m.resumeHandleFunc = func(_ context.Context, s session.Store, id string, _ ...agent.Option) (sessionHandle, error) {
		close(resumeEntered)
		<-releaseResume
		tr, err := s.Get(id)
		if err != nil {
			return nil, err
		}
		return newFakeSession(id, tr.Header.Cwd, tr.Header.Model, "openai", "medium", s, trust.NewMemoryManager(), nil), nil
	}

	openErrCh := make(chan error, 1)
	go func() {
		_, err := m.OpenSession(context.Background(), hdr.ID, OpenOptions{})
		openErrCh <- err
	}()

	<-resumeEntered
	if err := m.DeleteSession(context.Background(), hdr.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	close(releaseResume)

	if err := <-openErrCh; !errors.Is(err, session.ErrSessionNotFound) {
		t.Fatalf("expected concurrent Open during Delete to fail with ErrSessionNotFound, got %v", err)
	}
	if st := m.ActiveStatuses(); len(st) != 0 {
		t.Fatalf("deleted session leaked into ActiveStatuses: %+v", st)
	}
}

func TestCloseWaitsForSendRegisteredBackgroundWork(t *testing.T) {
	store := session.NewMemoryStore()
	statusBlocked := make(chan struct{})
	releaseStatus := make(chan struct{})
	streamEntered := make(chan struct{})
	streamExited := atomic.Bool{}

	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(fs *fakeSession) {
		fs.streamHook = func(ctx context.Context, _ *fakeSession, _ []agent.ContentPart) (string, error) {
			close(streamEntered)
			<-ctx.Done()
			time.Sleep(20 * time.Millisecond)
			streamExited.Store(true)
			return "", ctx.Err()
		}
	})

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID
	ms := m.getSession(sid)
	blockedOnce := atomic.Bool{}
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil && ev.Status.State == StateRunning && blockedOnce.CompareAndSwap(false, true) {
			close(statusBlocked)
			<-releaseStatus
		}
	})

	sendDone := make(chan error, 1)
	go func() {
		sendDone <- m.Send(context.Background(), sid, SendRequest{Text: "auto titled"})
	}()

	<-statusBlocked
	// Close runs while Send is still paused inside its status callback.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- m.Close(context.Background())
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseStatus)

	if err := <-sendDone; err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Regardless of whether runCtx canceled before entering StreamContent or inside it,
	// Close must not return while runInFlight is still true or after entering without exiting.
	ms.mu.Lock()
	stillInFlight := ms.runInFlight
	ms.mu.Unlock()
	if stillInFlight {
		t.Fatal("expected runInFlight to be false once Close returned")
	}
	select {
	case <-streamEntered:
		if !streamExited.Load() {
			t.Fatal("expected Close to wait for StreamContent to exit")
		}
	default:
	}
}

func TestOrderedEventDeliveryUnderConcurrentEmit(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID
	ms := m.getSession(sid)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	blockedOnce := atomic.Bool{}

	var mu sync.Mutex
	var ops []timeline.PatchOp
	var texts []string
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind != SessionEventPatch || ev.Patch == nil || ev.Patch.Item == nil {
			return
		}
		if blockedOnce.CompareAndSwap(false, true) {
			close(firstEntered)
			<-releaseFirst
		}
		mu.Lock()
		ops = append(ops, ev.Patch.Op)
		if ev.Patch.Item.Assistant != nil {
			texts = append(texts, ev.Patch.Item.Assistant.Text)
		}
		mu.Unlock()
	})

	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "a"})
	}()

	<-firstEntered
	// While goroutine A is blocked emitting OpAppend, goroutine B produces OpUpdate + MessageEnd.
	ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "b"})
	ms.handleAgentEvent(agent.MessageEndEvent{TurnID: "t1", MessageID: "m1", Text: "ab"})
	close(releaseFirst)
	<-doneA

	mu.Lock()
	defer mu.Unlock()
	if len(ops) != 3 || ops[0] != timeline.OpAppend || ops[1] != timeline.OpUpdate || ops[2] != timeline.OpUpdate {
		t.Fatalf("expected strictly ordered [append update update], got %v", ops)
	}
	if len(texts) != 3 || texts[0] != "a" || texts[1] != "ab" || texts[2] != "ab" {
		t.Fatalf("expected strictly ordered [a ab ab], got %v", texts)
	}
}

func TestReentrantCloseInRunningCallbackDoesNotDeadlock(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(fs *fakeSession) {
		fs.streamHook = func(ctx context.Context, _ *fakeSession, _ []agent.ContentPart) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}
	})

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID

	closeErrCh := make(chan error, 1)
	closedOnce := atomic.Bool{}
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventStatus && ev.Status != nil && ev.Status.State == StateRunning && closedOnce.CompareAndSwap(false, true) {
			closeErrCh <- m.Close(context.Background())
		}
	})

	sendErrCh := make(chan error, 1)
	go func() {
		sendErrCh <- m.Send(context.Background(), sid, SendRequest{Text: "reentrant close"})
	}()

	select {
	case err := <-closeErrCh:
		if err != nil {
			t.Fatalf("reentrant Close returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock: reentrant Close inside StateRunning callback did not return")
	}
	select {
	case err := <-sendErrCh:
		if err != nil {
			t.Fatalf("Send returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Send did not return after reentrant Close")
	}
}

func TestPanickingSubscriberIsolatedAndDispatcherRecovers(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID
	ms := m.getSession(sid)

	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventPatch {
			panic("boom subscriber")
		}
	})

	var mu sync.Mutex
	var got []string
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventPatch && ev.Patch != nil && ev.Patch.Item != nil && ev.Patch.Item.Assistant != nil {
			mu.Lock()
			got = append(got, ev.Patch.Item.Assistant.Text)
			mu.Unlock()
		}
	})

	ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "one"})
	ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "two"})
	ms.handleAgentEvent(agent.MessageEndEvent{TurnID: "t1", MessageID: "m1", Text: "onetwo"})

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0] != "one" || got[1] != "onetwo" || got[2] != "onetwo" {
		t.Fatalf("expected healthy subscriber to receive all 3 events despite panic, got %v", got)
	}
}

func TestAtomicApplyToEnqueueOrder(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID
	ms := m.getSession(sid)

	var mu sync.Mutex
	var ops []timeline.PatchOp
	var texts []string
	m.Subscribe(sid, func(ev SessionEvent) {
		if ev.Kind == SessionEventPatch && ev.Patch != nil && ev.Patch.Item != nil && ev.Patch.Item.Assistant != nil {
			mu.Lock()
			ops = append(ops, ev.Patch.Op)
			texts = append(texts, ev.Patch.Item.Assistant.Text)
			mu.Unlock()
		}
	})

	// Simulate an active dispatcher so concurrent handleAgentEvent calls must
	// enqueue strictly inside ms.mu right alongside reducer.Apply.
	ms.mu.Lock()
	ms.dispatching = true
	ms.mu.Unlock()

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: fmt.Sprintf("%d-", n)})
		}(i)
	}
	wg.Wait()

	ms.flushEvents()

	mu.Lock()
	defer mu.Unlock()
	if len(ops) != 20 {
		t.Fatalf("expected 20 patches, got %d", len(ops))
	}
	if ops[0] != timeline.OpAppend {
		t.Fatalf("expected first delivered patch to be OpAppend, got %v", ops)
	}
	for i := 1; i < len(ops); i++ {
		if ops[i] != timeline.OpUpdate {
			t.Fatalf("patch[%d]: expected OpUpdate, got %v", i, ops[i])
		}
		if len(texts[i]) <= len(texts[i-1]) {
			t.Fatalf("patch[%d] regressed: %q after %q", i, texts[i], texts[i-1])
		}
	}
}

func TestSubscribeSnapshotAtomicSeqAndErrors(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

	// Not open -> ErrSessionNotOpen.
	if _, _, err := m.SubscribeSnapshot("missing", func(SessionEvent) {}); !errors.Is(err, ErrSessionNotOpen) {
		t.Fatalf("expected ErrSessionNotOpen, got %v", err)
	}
	if _, _, err := m.SubscribeSnapshot("missing", nil); err == nil {
		t.Fatal("expected error for nil callback")
	}

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID
	ms := m.getSession(sid)

	// Emit one event before subscribing so snap.Seq > 0.
	ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "before"})

	var mu sync.Mutex
	var got []SessionEvent
	subSnap, unsub, err := m.SubscribeSnapshot(sid, func(ev SessionEvent) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("SubscribeSnapshot failed: %v", err)
	}
	if subSnap.Seq == 0 {
		t.Fatalf("expected subSnap.Seq > 0 after pre-subscribe event, got 0")
	}

	ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "after1"})
	ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "after2"})

	mu.Lock()
	if len(got) != 2 {
		t.Fatalf("expected 2 post-subscribe events, got %d", len(got))
	}
	if got[0].Seq <= subSnap.Seq || got[1].Seq <= got[0].Seq {
		t.Fatalf("expected strictly increasing Seq > %d, got %d, %d", subSnap.Seq, got[0].Seq, got[1].Seq)
	}
	mu.Unlock()

	unsub()
	ms.handleAgentEvent(agent.MessageDeltaEvent{TurnID: "t1", MessageID: "m1", Text: "after-unsub"})

	mu.Lock()
	if len(got) != 2 {
		t.Fatalf("expected no events after unsub, got %d", len(got))
	}
	mu.Unlock()

	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.SubscribeSnapshot(sid, func(SessionEvent) {}); !errors.Is(err, agent.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed after Close, got %v", err)
	}
}

func TestStaleHandleEpochDroppedAfterReload(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sid := snap.SessionID
	oldMS := m.getSession(sid)
	oldEpoch := snap.Epoch
	if oldEpoch == 0 {
		t.Fatal("expected non-zero initial handle epoch")
	}

	// Simulate an old handle dispatcher emitting a stale Conflict after reload.
	reloaded, err := m.ReloadSession(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Epoch <= oldEpoch {
		t.Fatalf("expected reloaded epoch > %d, got %d", oldEpoch, reloaded.Epoch)
	}

	var mu sync.Mutex
	var conflicts []SessionEvent
	var statuses []SessionEvent
	_, unsub, err := m.SubscribeSnapshot(sid, func(ev SessionEvent) {
		mu.Lock()
		switch ev.Kind {
		case SessionEventConflict:
			conflicts = append(conflicts, ev)
		case SessionEventStatus:
			statuses = append(statuses, ev)
		}
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()

	// Even with a higher Seq than the reloaded handle's Seq, old Epoch must be dropped.
	m.emitSession(SessionEvent{SessionID: sid, Epoch: oldEpoch, Seq: 999, Kind: SessionEventConflict, Message: "stale conflict"})
	staleStatus := SessionStatus{SessionID: sid, State: StateRunning, HasConflict: true}
	m.emitSession(SessionEvent{SessionID: sid, Epoch: oldEpoch, Seq: 1000, Kind: SessionEventStatus, Status: &staleStatus})
	_ = oldMS

	mu.Lock()
	defer mu.Unlock()
	if len(conflicts) != 0 || len(statuses) != 0 {
		t.Fatalf("expected stale epoch events dropped, got conflicts=%d statuses=%d", len(conflicts), len(statuses))
	}
}

func TestCreateSessionPreservesProvider(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "key-a")
	t.Setenv("OPENROUTER_API_KEY", "key-b")

	store := session.NewMemoryStore()
	trustMgr := trust.NewMemoryManager()
	models := []config.ModelEntry{
		{
			ID:       "gpt-4o",
			Label:    "GPT-4o (OpenAI)",
			Provider: "openai",
		},
		{
			ID:       "gpt-4o",
			Label:    "GPT-4o (OpenRouter)",
			Provider: "openrouter",
		},
	}
	cfgStore := config.NewMemoryStore(config.Config{Models: models})
	catalog := config.NewCatalog(models)

	m, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      catalog,
		TrustManager: trustMgr,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	projDir := t.TempDir()
	snap, err := m.CreateSession(context.Background(), CreateOptions{
		Cwd:      projDir,
		Model:    "gpt-4o",
		Provider: "openrouter",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if snap.Provider != "openrouter" {
		t.Fatalf("expected provider=openrouter model=%q, got provider=%q", snap.Model, snap.Provider)
	}
}

func TestUpdateCatalogConcurrentRace(t *testing.T) {
	store := session.NewMemoryStore()
	trustMgr := trust.NewMemoryManager()
	projDir := t.TempDir()
	m, err := NewManager(Options{
		SessionStore: store,
		Catalog:      config.NewCatalog(nil),
		TrustManager: trustMgr,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	var seq atomic.Int64
	m.newHandleFunc = func(opts ...agent.Option) (sessionHandle, error) {
		id := fmt.Sprintf("s-cat-%d", seq.Add(1))
		if _, err := store.Create(session.Header{
			Version:       session.SchemaVersion,
			ID:            id,
			Cwd:           projDir,
			Model:         "demo-model",
			Provider:      "openai",
			ThinkingLevel: "medium",
			CreatedAt:     time.Now().UTC(),
			UpdatedAt:     time.Now().UTC(),
		}); err != nil {
			return nil, err
		}
		return newFakeSession(id, projDir, "demo-model", "openai", "medium", store, trustMgr, nil), nil
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = m.Close(ctx)
	}()

	var wg sync.WaitGroup
	wg.Add(3)

	go func() {
		defer wg.Done()
		for i := range 30 {
			cat := config.NewCatalog([]config.ModelEntry{
				{
					ID:            "demo-model",
					Provider:      "openai",
					ContextWindow: config.IntVal(100000 + i*1000),
					ImageLimits:   &config.ImageInputLimits{MaxWidthPx: 1024 + i},
				},
			})
			m.UpdateCatalog(cat)
		}
	}()

	go func() {
		defer wg.Done()
		for range 30 {
			_ = m.lookupContextWindow("openai", "demo-model")
			_ = m.lookupImageLimits("openai", "demo-model")
		}
	}()

	go func() {
		defer wg.Done()
		for range 10 {
			if _, err := m.CreateSession(context.Background(), CreateOptions{
				Cwd:      projDir,
				Model:    "demo-model",
				Provider: "openai",
			}); err != nil {
				t.Errorf("CreateSession: %v", err)
				return
			}
		}
	}()

	wg.Wait()
}

func TestRunOutcomes(t *testing.T) {
	for _, outcome := range []RunOutcome{RunCompleted, RunFailed, RunAborted} {
		t.Run(string(outcome), func(t *testing.T) {
			m := newTestManager(t, session.NewMemoryStore(), trust.NewMemoryManager(), time.Now, func(fs *fakeSession) {
				fs.streamHook = func(ctx context.Context, s *fakeSession, _ []agent.ContentPart) (string, error) {
					if outcome == RunAborted {
						<-ctx.Done()
						return "", errors.New("canceled by user")
					}
					s.emit(agent.AgentSettledEvent{Reason: map[bool]string{true: "error", false: "completed"}[outcome == RunFailed]})
					return "", nil
				}
			})
			snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			terminal := make(chan GlobalEvent, 3)
			defer m.SubscribeGlobal(func(ev GlobalEvent) {
				if ev.Outcome != "" {
					terminal <- ev
				}
			})()
			if err = m.Send(context.Background(), snap.SessionID, SendRequest{Text: "test"}); err != nil {
				t.Fatal(err)
			}
			if outcome == RunAborted {
				if err = m.Abort(snap.SessionID); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case ev := <-terminal:
				if ev.RunID == 0 || ev.Outcome != outcome {
					t.Fatalf("unexpected %+v", ev)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing terminal event")
			}
		})
	}
}

func TestPendingRequestsAcrossSessions(t *testing.T) {
	a, b := newApprovalBroker(nil), newApprovalBroker(nil)
	m := &SessionManager{sessions: map[string]*managedSession{"a": {broker: a}, "b": {broker: b}}}
	b.Prepare("same")
	a.Prepare("same")
	b.Prepare("same")
	got := m.PendingRequests()
	if len(got) != 2 || got[0].SessionID != "b" || got[1].Order <= got[0].Order {
		t.Fatal(got)
	}
	if err := b.Resolve("same", agent.ApprovalDecision{}); err != nil {
		t.Fatal(err)
	}
	if got = m.PendingRequests(); len(got) != 1 || got[0].SessionID != "a" {
		t.Fatal(got)
	}
	a.CancelAll()
	if len(m.PendingRequests()) != 0 {
		t.Fatal("stale approval")
	}
}
