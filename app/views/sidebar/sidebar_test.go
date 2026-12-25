package sidebar

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type stubRunner struct {
	mu          sync.Mutex
	globalSubs  []func(runner.GlobalEvent)
	createCalls []runner.CreateOptions
	deleteCalls []string
}

func (s *stubRunner) CreateSession(_ context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
	s.mu.Lock()
	s.createCalls = append(s.createCalls, opts)
	s.mu.Unlock()
	return &runner.SessionSnapshot{
		SessionID: "created-1",
		Cwd:       opts.Cwd,
		Model:     opts.Model,
		Status:    runner.SessionStatus{SessionID: "created-1", State: runner.StateIdle},
	}, nil
}

func (s *stubRunner) DeleteSession(_ context.Context, sid string) error {
	s.mu.Lock()
	s.deleteCalls = append(s.deleteCalls, sid)
	s.mu.Unlock()
	return nil
}

func (s *stubRunner) SubscribeGlobal(fn func(runner.GlobalEvent)) func() {
	s.mu.Lock()
	idx := len(s.globalSubs)
	s.globalSubs = append(s.globalSubs, fn)
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if idx < len(s.globalSubs) {
				s.globalSubs[idx] = nil
			}
			s.mu.Unlock()
		})
	}
}

func (s *stubRunner) ActiveStatuses() map[string]runner.SessionStatus {
	return map[string]runner.SessionStatus{}
}

func (s *stubRunner) emitGlobal(ev runner.GlobalEvent) {
	s.mu.Lock()
	fns := slices.Clone(s.globalSubs)
	s.mu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn(ev)
		}
	}
}

type stubProjects struct {
	mu        sync.Mutex
	groups    []projects.ProjectView
	forkCalls []struct{ sid, cwd string }
}

func (p *stubProjects) List(_ context.Context) ([]projects.ProjectView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.groups), nil
}

func (p *stubProjects) RegisterProject(string) error { return nil }

func (p *stubProjects) ForkToNewCwd(sid, targetCwd, _ string) (*session.Summary, error) {
	p.mu.Lock()
	p.forkCalls = append(p.forkCalls, struct{ sid, cwd string }{sid, targetCwd})
	p.mu.Unlock()
	return &session.Summary{ID: "forked-1", Cwd: targetCwd}, nil
}

func waitFrame(t *testing.T, tt *ui.Tester, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	tt.Frame()
	if !cond() {
		t.Fatalf("timed out waiting for %s; texts=%v", desc, tt.Texts())
	}
}

func TestSidebarSearchEmptyProjectCollapseAndTheme(t *testing.T) {
	fr := &stubRunner{}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	fp := &stubProjects{
		groups: []projects.ProjectView{
			{
				Cwd:    "/work/alpha",
				Name:   "alpha",
				Exists: true,
				Sessions: []session.Summary{
					{ID: "s1", Title: "Refactor router", Model: "anthropic/claude-sonnet-4", UpdatedAt: now.Add(-5 * time.Minute)},
				},
			},
			{
				Cwd:    "/work/empty",
				Name:   "empty-proj",
				Exists: true,
			},
		},
	}

	sb := state.NewSidebarState(fr, fp, state.SidebarOptions{
		ResolveNewSessionDefaults: func() (state.ModelSelection, bool) {
			return state.ModelSelection{ID: "claude-sonnet-4", Provider: "anthropic", ThinkingLevel: "medium"}, true
		},
	})
	var pickedTheme theme.Mode
	tt := ui.NewTester(func() {
		ui.OnCleanup(sb.Dispose)
		View(sb, nil, Options{
			PickDirectory: func(string) (string, error) { return "/work/picked", nil },
			ApplyTheme: func(m theme.Mode, sig *ui.Signal[theme.Mode]) {
				pickedTheme = m
				sig.Set(m)
			},
			Now: func() time.Time { return now },
		})
	}, 320, 720)
	defer tt.Close()

	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("Refactor router") && tt.HasText("empty-proj") && tt.HasText("暂无会话")
	}, "groups and empty project rendered")

	// Collapse and expand group.
	if err := tt.Click("alpha"); err != nil {
		t.Fatalf("collapse alpha: %v", err)
	}
	tt.Frame()
	if tt.HasText("Refactor router") {
		t.Fatal("expected session hidden when collapsed")
	}
	if err := tt.Click("alpha"); err != nil {
		t.Fatalf("expand alpha: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Refactor router") {
		t.Fatal("expected session visible after expand")
	}

	// Search by model keyword and clear.
	sb.SearchQuery.Set("sonnet")
	tt.Frame()
	if !tt.HasText("Refactor router") || tt.HasText("empty-proj") {
		t.Fatalf("unexpected search results: %v", tt.Texts())
	}
	if err := tt.Click("清空搜索"); err != nil {
		t.Fatalf("clear search: %v", err)
	}
	tt.Frame()
	if !tt.HasText("empty-proj") {
		t.Fatal("expected empty-proj restored after clearing search")
	}

	// New session via directory picker.
	if err := tt.Click("新建会话"); err != nil {
		t.Fatalf("click new session: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return len(fr.createCalls) == 1 && fr.createCalls[0].Cwd == "/work/picked"
	}, "new session created from picked dir")

	// Theme button triggers injected ApplyTheme (never touches mygo.Theme.SetSource).
	if err := tt.Click("Dark"); err != nil {
		t.Fatalf("click Dark theme: %v", err)
	}
	if pickedTheme != theme.ModeDark {
		t.Fatalf("expected ModeDark, got %v", pickedTheme)
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestSidebarDeleteConfirmAndBusyDisable(t *testing.T) {
	fr := &stubRunner{}
	fp := &stubProjects{
		groups: []projects.ProjectView{
			{
				Cwd:    "/work/alpha",
				Name:   "alpha",
				Exists: true,
				Sessions: []session.Summary{
					{ID: "s1", Title: "Idle chat"},
				},
			},
		},
	}

	sb := state.NewSidebarState(fr, fp, state.SidebarOptions{})
	tt := ui.NewTester(func() {
		ui.OnCleanup(sb.Dispose)
		View(sb, nil, Options{
			ApplyTheme: func(m theme.Mode, sig *ui.Signal[theme.Mode]) { sig.Set(m) },
		})
	}, 360, 640)
	defer tt.Close()

	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("Idle chat") }, "session rendered")

	// Mark running -> shows spinner & blocks delete.
	st := runner.SessionStatus{SessionID: "s1", State: runner.StateRunning}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s1", Status: &st})
	waitFrame(t, tt, time.Second, func() bool { return sb.IsSessionBusyPeek("s1") }, "s1 marked running")
	_ = tt.Click("删除会话 s1")
	tt.Frame()
	if tt.HasText("删除后无法恢复磁盘上的会话记录。") {
		t.Fatal("delete dialog must not open while session is running")
	}

	// Mark awaiting approval -> badge visible.
	ap := runner.SessionStatus{SessionID: "s1", State: runner.StateAwaitingApproval, PendingApprovals: 1}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s1", Status: &ap})
	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("待审批") }, "awaiting approval badge")

	// Return to idle -> delete confirm Cancel does not delete.
	idle := runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s1", Status: &idle})
	waitFrame(t, tt, time.Second, func() bool { return !sb.IsSessionBusyPeek("s1") }, "s1 idle")

	if err := tt.Click("删除会话 s1"); err != nil {
		t.Fatalf("click delete: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("Cancel") && tt.HasText("Delete") }, "alert dialog open")
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	tt.Frame()
	fr.mu.Lock()
	delAfterCancel := len(fr.deleteCalls)
	fr.mu.Unlock()
	if delAfterCancel != 0 {
		t.Fatalf("expected 0 deletes after Cancel, got %d", delAfterCancel)
	}

	// Open again and click Delete -> invokes DeleteSession.
	if err := tt.Click("删除会话 s1"); err != nil {
		t.Fatalf("click delete again: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("Delete") }, "alert dialog reopened")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("click confirm delete: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return len(fr.deleteCalls) == 1 && fr.deleteCalls[0] == "s1"
	}, "delete executed")

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestSidebarMissingCwdDialogBranches(t *testing.T) {
	fr := &stubRunner{}
	fp := &stubProjects{}
	var openedID string
	var openedOpts runner.OpenOptions

	sb := state.NewSidebarState(fr, fp, state.SidebarOptions{
		OnOpenSession: func(id string, opts runner.OpenOptions) {
			openedID = id
			openedOpts = opts
		},
	})
	tt := ui.NewTester(func() {
		ui.OnCleanup(sb.Dispose)
		View(sb, nil, Options{
			PickDirectory: func(string) (string, error) { return "/work/fork-target", nil },
			ApplyTheme:    func(m theme.Mode, sig *ui.Signal[theme.Mode]) { sig.Set(m) },
		})
	}, 640, 640)
	defer tt.Close()

	// Cancel branch.
	sb.ShowMissingCwd("old-1", &session.MissingCwdError{SessionID: "old-1", OriginalCwd: "/deleted/repo"})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("/deleted/repo") && tt.HasText("继续打开（Continue）")
	}, "missing cwd modal open")
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	tt.Frame()
	if sb.MissingCwdModal.Peek() != nil {
		t.Fatal("expected modal closed after cancel")
	}

	// Continue branch.
	sb.ShowMissingCwd("old-1", &session.MissingCwdError{SessionID: "old-1", OriginalCwd: "/deleted/repo"})
	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("继续打开（Continue）") }, "modal reopened")
	if err := tt.Click("继续打开（Continue）"); err != nil {
		t.Fatalf("click continue: %v", err)
	}
	tt.Frame()
	if openedID != "old-1" || openedOpts.MissingCwdPolicy != session.MissingCwdContinue {
		t.Fatalf("unexpected continue call: id=%q opts=%+v", openedID, openedOpts)
	}

	// Fork branch.
	sb.ShowMissingCwd("old-2", &session.MissingCwdError{SessionID: "old-2", OriginalCwd: "/deleted/repo2"})
	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("Fork 到新目录…") }, "modal open for fork")
	if err := tt.Click("Fork 到新目录…"); err != nil {
		t.Fatalf("click fork: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return openedID == "forked-1"
	}, "forked session opened")

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}
