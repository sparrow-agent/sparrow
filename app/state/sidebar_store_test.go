package state

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type fakeSidebarRunner struct {
	mu             sync.Mutex
	activeStatuses map[string]runner.SessionStatus
	globalSubs     []func(runner.GlobalEvent)
	createFn       func(ctx context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error)
	deleteFn       func(ctx context.Context, sessionID string) error
	createCalls    []runner.CreateOptions
	deleteCalls    []string
}

func newFakeSidebarRunner() *fakeSidebarRunner {
	return &fakeSidebarRunner{activeStatuses: make(map[string]runner.SessionStatus)}
}

func (f *fakeSidebarRunner) CreateSession(ctx context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
	f.mu.Lock()
	f.createCalls = append(f.createCalls, opts)
	fn := f.createFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	return &runner.SessionSnapshot{
		SessionID: "new-s1",
		Cwd:       opts.Cwd,
		Model:     opts.Model,
		Status:    runner.SessionStatus{SessionID: "new-s1", State: runner.StateIdle},
	}, nil
}

func (f *fakeSidebarRunner) DeleteSession(ctx context.Context, sid string) error {
	f.mu.Lock()
	f.deleteCalls = append(f.deleteCalls, sid)
	fn := f.deleteFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid)
	}
	return nil
}

func (f *fakeSidebarRunner) SubscribeGlobal(fn func(runner.GlobalEvent)) func() {
	f.mu.Lock()
	idx := len(f.globalSubs)
	f.globalSubs = append(f.globalSubs, fn)
	f.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			if idx < len(f.globalSubs) {
				f.globalSubs[idx] = nil
			}
			f.mu.Unlock()
		})
	}
}

func (f *fakeSidebarRunner) ActiveStatuses() map[string]runner.SessionStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]runner.SessionStatus, len(f.activeStatuses))
	for k, v := range f.activeStatuses {
		out[k] = v
	}
	return out
}

func (f *fakeSidebarRunner) emitGlobal(ev runner.GlobalEvent) {
	f.mu.Lock()
	fns := slices.Clone(f.globalSubs)
	f.mu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn(ev)
		}
	}
}

type fakeSidebarProjects struct {
	mu         sync.Mutex
	groups     []projects.ProjectView
	listFn     func(ctx context.Context) ([]projects.ProjectView, error)
	registerFn func(cwd string) error
	forkFn     func(sessionID, targetCwd, title string) (*session.Summary, error)
	registered []string
	listCalls  atomic.Int64
	forkCalls  []struct{ sid, cwd, title string }
}

func (p *fakeSidebarProjects) List(ctx context.Context) ([]projects.ProjectView, error) {
	p.listCalls.Add(1)
	p.mu.Lock()
	fn := p.listFn
	g := slices.Clone(p.groups)
	p.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return g, nil
}

func (p *fakeSidebarProjects) RegisterProject(cwd string) error {
	p.mu.Lock()
	p.registered = append(p.registered, cwd)
	fn := p.registerFn
	p.mu.Unlock()
	if fn != nil {
		return fn(cwd)
	}
	return nil
}

func (p *fakeSidebarProjects) ForkToNewCwd(sid, targetCwd, title string) (*session.Summary, error) {
	p.mu.Lock()
	p.forkCalls = append(p.forkCalls, struct{ sid, cwd, title string }{sid, targetCwd, title})
	fn := p.forkFn
	p.mu.Unlock()
	if fn != nil {
		return fn(sid, targetCwd, title)
	}
	return &session.Summary{ID: "forked-1", Cwd: targetCwd, Title: title}, nil
}

func TestSidebarStateStatusCloneAndSearchAndRefreshCoalescing(t *testing.T) {
	fr := newFakeSidebarRunner()
	fr.activeStatuses["s1"] = runner.SessionStatus{SessionID: "s1", State: runner.StateRunning}

	fp := &fakeSidebarProjects{
		groups: []projects.ProjectView{
			{
				Cwd:    "/work/alpha",
				Name:   "alpha",
				Exists: true,
				Sessions: []session.Summary{
					{ID: "s1", Title: "Fix parser bug", Model: "claude-sonnet-4"},
				},
			},
			{
				Cwd:    "/work/beta",
				Name:   "beta",
				Exists: true,
			},
		},
	}

	sb := NewSidebarState(fr, fp, SidebarOptions{})
	tt := ui.NewTester(func() {
		sb.Bind(ui.Current())
		ui.OnCleanup(sb.Dispose)
	}, 400, 600)
	defer tt.Close()

	waitFor(t, tt, time.Second, func() bool {
		return len(sb.Groups.Peek()) == 2
	}, "initial project list loaded")

	// ActiveStatuses seeded on mount.
	if !sb.IsSessionBusyPeek("s1") {
		t.Fatal("expected s1 busy from seeded ActiveStatuses")
	}

	// Global status update clones map without mutating previous snapshot.
	prevMap := sb.Statuses.Peek()
	st2 := runner.SessionStatus{SessionID: "s2", State: runner.StateAwaitingApproval, PendingApprovals: 1}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s2", Status: &st2})
	waitFor(t, tt, time.Second, func() bool {
		return sb.IsSessionBusyPeek("s2")
	}, "s2 status updated")
	if _, leaked := prevMap["s2"]; leaked {
		t.Fatal("previous Statuses map was mutated in place")
	}

	// Search filters groups via memo.
	sb.SearchQuery.Set("parser")
	tt.Frame()
	filtered := sb.FilteredGroups.Get()
	if len(filtered) != 1 || filtered[0].Name != "alpha" {
		t.Fatalf("unexpected filtered groups: %+v", filtered)
	}
	sb.SearchQuery.Set("")
	tt.Frame()
	if len(sb.FilteredGroups.Get()) != 2 {
		t.Fatalf("expected all groups after clearing search")
	}

	// Rapid ListDirty bursts coalesce into single-flight refreshes.
	blockCh := make(chan struct{})
	startedCh := make(chan struct{}, 1)
	var maxInFlight, curInFlight atomic.Int64
	fp.mu.Lock()
	fp.listFn = func(_ context.Context) ([]projects.ProjectView, error) {
		n := curInFlight.Add(1)
		for {
			old := maxInFlight.Load()
			if n <= old || maxInFlight.CompareAndSwap(old, n) {
				break
			}
		}
		select {
		case startedCh <- struct{}{}:
		default:
		}
		<-blockCh
		curInFlight.Add(-1)
		return fp.groups, nil
	}
	fp.mu.Unlock()

	for range 10 {
		fr.emitGlobal(runner.GlobalEvent{ListDirty: true})
	}
	<-startedCh
	close(blockCh)
	waitFor(t, tt, time.Second, func() bool {
		return !sb.Loading.Peek()
	}, "coalesced refresh finished")
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("expected max 1 concurrent projects.List, got %d", got)
	}
}

func TestSidebarStateNewSessionMissingModelAndActions(t *testing.T) {
	fr := newFakeSidebarRunner()
	fp := &fakeSidebarProjects{}

	var (
		hasModel   bool
		createdID  string
		openedID   string
		openedOpts runner.OpenOptions
	)
	sb := NewSidebarState(fr, fp, SidebarOptions{
		ResolveNewSessionDefaults: func() (ModelSelection, bool) {
			if !hasModel {
				return ModelSelection{}, false
			}
			return ModelSelection{ID: "claude-sonnet-4", Provider: "gateway-b", ThinkingLevel: "medium"}, true
		},
		OnSessionCreated: func(snap *runner.SessionSnapshot) {
			createdID = snap.SessionID
		},
		OnOpenSession: func(id string, opts runner.OpenOptions) {
			openedID = id
			openedOpts = opts
		},
	})

	tt := ui.NewTester(func() {
		sb.Bind(ui.Current())
		ui.OnCleanup(sb.Dispose)
	}, 400, 600)
	defer tt.Close()

	// Missing default model -> inline error, no CreateSession call.
	sb.NewSessionInCwd("/work/alpha")
	tt.Frame()
	if sb.ErrorMsg.Peek() == "" {
		t.Fatal("expected error message when default model is missing")
	}
	if len(fr.createCalls) != 0 {
		t.Fatal("CreateSession should not be called without default model")
	}

	// With default model -> registers project, creates session, activates it.
	hasModel = true
	sb.NewSessionInCwd("/work/alpha")
	waitFor(t, tt, time.Second, func() bool {
		return createdID == "new-s1"
	}, "session created")
	if len(fp.registered) != 1 || fp.registered[0] != "/work/alpha" {
		t.Fatalf("expected /work/alpha registered, got %v", fp.registered)
	}
	if len(fr.createCalls) != 1 || fr.createCalls[0].Provider != "gateway-b" {
		t.Fatalf("expected Provider=gateway-b forwarded to CreateSession, got %+v", fr.createCalls)
	}

	// Missing Cwd Continue flow.
	sb.ShowMissingCwd("old-s1", &session.MissingCwdError{SessionID: "old-s1", OriginalCwd: "/gone/dir"})
	if sb.MissingCwdModal.Peek() == nil {
		t.Fatal("expected MissingCwdModal set")
	}
	sb.ContinueMissingCwd()
	if sb.MissingCwdModal.Peek() != nil {
		t.Fatal("expected MissingCwdModal cleared")
	}
	if openedID != "old-s1" || openedOpts.MissingCwdPolicy != session.MissingCwdContinue {
		t.Fatalf("unexpected Continue open: id=%q opts=%+v", openedID, openedOpts)
	}

	// Missing Cwd Fork flow.
	sb.ShowMissingCwd("old-s2", &session.MissingCwdError{SessionID: "old-s2", OriginalCwd: "/gone/dir2"})
	sb.ForkMissingCwd("/new/dir")
	waitFor(t, tt, time.Second, func() bool {
		return openedID == "forked-1"
	}, "forked session opened")

	// ConfirmDelete blocks busy session.
	busy := runner.SessionStatus{SessionID: "s-busy", State: runner.StateRunning}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s-busy", Status: &busy})
	waitFor(t, tt, time.Second, func() bool { return sb.IsSessionBusyPeek("s-busy") }, "busy status set")
	sb.ConfirmDelete(&session.Summary{ID: "s-busy"})
	tt.Frame()
	if len(fr.deleteCalls) != 0 {
		t.Fatal("busy session must not be deleted")
	}

	// ConfirmDelete deletes idle session and surfaces errors.
	fr.mu.Lock()
	fr.deleteFn = func(_ context.Context, _ string) error { return errors.New("boom") }
	fr.mu.Unlock()
	sb.ConfirmDelete(&session.Summary{ID: "s-idle"})
	waitFor(t, tt, time.Second, func() bool {
		return sb.ErrorMsg.Peek() != ""
	}, "delete error surfaced")
}

func TestSidebarStateDisposeSafetyUnderRace(t *testing.T) {
	fr := newFakeSidebarRunner()
	fp := &fakeSidebarProjects{}
	sb := NewSidebarState(fr, fp, SidebarOptions{})
	tt := ui.NewTester(func() {
		sb.Bind(ui.Current())
		ui.OnCleanup(sb.Dispose)
	}, 400, 600)

	// Frame drains posts until the queue is empty. Pause producers after
	// their first event so returning from Frame never depends on scheduling.
	st := runner.SessionStatus{SessionID: "s1", State: runner.StateRunning}
	ev := runner.GlobalEvent{SessionID: "s1", Status: &st, ListDirty: true}
	var ready, workers sync.WaitGroup
	resume := make(chan struct{})
	for range 4 {
		ready.Add(1)
		workers.Go(func() {
			fr.emitGlobal(ev)
			ready.Done()
			<-resume
			for range 64 {
				fr.emitGlobal(ev)
			}
		})
	}
	ready.Wait()
	tt.Frame()
	if got := sb.Statuses.Peek()["s1"].State; got != runner.StateRunning {
		t.Errorf("status before close = %v, want running", got)
	}

	// Race a bounded burst with cleanup, then verify Close itself unsubscribed.
	close(resume)
	tt.Close()
	workers.Wait()
	fr.mu.Lock()
	for _, fn := range fr.globalSubs {
		if fn != nil {
			t.Error("global subscription still active after Close")
		}
	}
	fr.mu.Unlock()
	sb.Dispose() // idempotent
}

func TestSidebarStateLateCreateAndForkDoNotOverrideNewerNavigation(t *testing.T) {
	fr := newFakeSidebarRunner()
	fp := &fakeSidebarProjects{}

	createBlock := make(chan struct{})
	createStarted := make(chan struct{}, 1)
	fr.createFn = func(_ context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
		createStarted <- struct{}{}
		<-createBlock
		return &runner.SessionSnapshot{SessionID: "late-create", Cwd: opts.Cwd}, nil
	}

	forkBlock := make(chan struct{})
	forkStarted := make(chan struct{}, 1)
	fp.forkFn = func(_, targetCwd, _ string) (*session.Summary, error) {
		forkStarted <- struct{}{}
		<-forkBlock
		return &session.Summary{ID: "late-fork", Cwd: targetCwd}, nil
	}

	var events []string
	sb := NewSidebarState(fr, fp, SidebarOptions{
		ResolveNewSessionDefaults: func() (ModelSelection, bool) {
			return ModelSelection{ID: "m1", Provider: "p1"}, true
		},
		OnSessionCreated: func(snap *runner.SessionSnapshot) {
			events = append(events, "create:"+snap.SessionID)
		},
		OnOpenSession: func(id string, _ runner.OpenOptions) {
			events = append(events, "open:"+id)
		},
	})

	tt := ui.NewTester(func() {
		sb.Bind(ui.Current())
		ui.OnCleanup(sb.Dispose)
	}, 400, 600)
	defer tt.Close()

	// Start Create(A), then user opens B before Create completes.
	sb.NewSessionInCwd("/work/a")
	<-createStarted
	sb.OpenSession("session-b")
	close(createBlock)

	waitFor(t, tt, time.Second, func() bool {
		return fp.listCalls.Load() >= 2
	}, "list refreshed after late create")
	tt.Frame()
	if sb.ActiveSessionID.Peek() == "late-create" {
		t.Fatal("late CreateSession must not overwrite ActiveSessionID directly")
	}
	if slices.Contains(events, "create:late-create") {
		t.Fatalf("late CreateSession should not fire OnSessionCreated, events=%v", events)
	}

	// Start Fork(F), then user opens C before Fork completes.
	sb.ShowMissingCwd("old-s", &session.MissingCwdError{SessionID: "old-s", OriginalCwd: "/gone"})
	sb.ForkMissingCwd("/work/fork-dir")
	<-forkStarted
	sb.OpenSession("session-c")
	close(forkBlock)

	waitFor(t, tt, time.Second, func() bool {
		return fp.listCalls.Load() >= 3
	}, "list refreshed after late fork")
	tt.Frame()
	if slices.Contains(events, "open:late-fork") {
		t.Fatalf("late Fork should not fire OnOpenSession, events=%v", events)
	}
}

func TestDeletionBlocksTerminalAdmission(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	r := newFakeSidebarRunner()
	r.deleteFn = func(context.Context, string) error { close(entered); <-release; return errors.New("failed") }
	sb := NewSidebarState(r, &fakeSidebarProjects{}, SidebarOptions{})
	defer sb.Dispose()
	id := "deletion-barrier"
	sb.ConfirmDelete(&session.Summary{ID: id})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("delete not started")
	}
	if stop, err := workspace.AdmitTerminal(id); err == nil {
		stop()
		close(release)
		t.Fatal("admitted while deleting")
	}
	close(release)
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if stop, err := workspace.AdmitTerminal(id); err == nil {
			stop()
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("failed deletion still blocks launch")
}
