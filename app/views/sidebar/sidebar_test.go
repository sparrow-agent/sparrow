package sidebar

import (
	"context"
	"os"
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
	"github.com/sparrow-agent/sparrow/core/timeline"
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

func TestSidebarProjectCollapseSearchModalAndNewDraft(t *testing.T) {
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

	newDraftCalled := false
	var openedID string
	sb := state.NewSidebarState(fr, fp, state.SidebarOptions{
		OnNewDraft:    func() { newDraftCalled = true },
		OnOpenSession: func(id string, _ runner.OpenOptions) { openedID = id },
		ResolveNewSessionDefaults: func() (state.ModelSelection, bool) {
			return state.ModelSelection{ID: "claude-sonnet-4", Provider: "anthropic", ThinkingLevel: "medium"}, true
		},
	})
	tt := ui.NewTester(func() {
		ui.OnCleanup(sb.Dispose)
		View(sb, nil, Options{
			PickDirectory: func(string) (string, error) { return "/work/picked", nil },
			Now:           func() time.Time { return now },
		})
	}, 640, 720)
	defer tt.Close()

	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("Refactor router") && tt.HasText("empty-proj") && tt.HasText("最近会话")
	}, "groups and recent sessions rendered")

	// Global new session enters draft screen rather than opening directory picker.
	if err := tt.Click("新建会话"); err != nil {
		t.Fatalf("click new session: %v", err)
	}
	if !newDraftCalled {
		t.Fatal("expected OnNewDraft called")
	}

	// Project-level "+" creates a session directly in that project's cwd.
	if err := tt.Click("在 alpha 新建会话"); err != nil {
		t.Fatalf("click project plus: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return len(fr.createCalls) == 1 && fr.createCalls[0].Cwd == "/work/alpha"
	}, "new session created directly in alpha")

	// Collapse project group hides its row under project tree (recent section still shows it).
	if err := tt.Click("alpha"); err != nil {
		t.Fatalf("collapse alpha: %v", err)
	}
	tt.Frame()
	if !sb.CollapsedSignal("/work/alpha").Peek() {
		t.Fatal("expected alpha collapsed")
	}

	// Search modal filters by model keyword, opens on click, and clears cleanly.
	if err := tt.Click("搜索会话"); err != nil {
		t.Fatalf("open search modal: %v", err)
	}
	tt.Frame()
	if !tt.HasText("范围：项目名、目录路径、会话标题、服务商、模型与标识（不含消息正文）") {
		t.Fatalf("expected search scope hint, texts=%v", tt.Texts())
	}
	sb.SearchQuery.Set("sonnet")
	tt.Frame()
	if !tt.HasText("Refactor router") {
		t.Fatalf("expected search match in modal, texts=%v", tt.Texts())
	}
	if err := tt.Click("清空搜索"); err != nil {
		t.Fatalf("clear search: %v", err)
	}
	tt.Frame()
	if err := tt.Click("关闭搜索"); err != nil {
		t.Fatalf("close search: %v", err)
	}
	tt.Frame()

	// Re-open search and click result to navigate.
	sb.SearchOpen.Set(true)
	tt.Frame()
	sb.SearchQuery.Set("router")
	tt.Frame()
	if err := tt.Click("Refactor router"); err != nil {
		t.Fatalf("click search result: %v", err)
	}
	tt.Frame()
	if openedID != "s1" || sb.SearchOpen.Peek() {
		t.Fatalf("expected openedID=s1 and search closed, got id=%q open=%v", openedID, sb.SearchOpen.Peek())
	}

	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		tt.Frame()
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestSidebarPendingApprovalsSurviveCollapseAndJump(t *testing.T) {
	fr := &stubRunner{}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	fp := &stubProjects{
		groups: []projects.ProjectView{
			{
				Cwd:    "/work/alpha",
				Name:   "alpha",
				Exists: true,
				Sessions: []session.Summary{
					{ID: "s1", Title: "Verify restore", UpdatedAt: now.Add(-2 * time.Minute)},
				},
			},
		},
	}

	var openedID string
	sb := state.NewSidebarState(fr, fp, state.SidebarOptions{
		OnOpenSession: func(id string, _ runner.OpenOptions) { openedID = id },
		SnapshotSession: func(sid string) (*runner.SessionSnapshot, error) {
			if sid != "s1" {
				return nil, runner.ErrSessionNotOpen
			}
			return &runner.SessionSnapshot{
				SessionID: "s1",
				Cwd:       "/work/alpha",
				Timeline: timeline.Snapshot{
					Items: []timeline.Item{
						{
							ID:        "approval:a1",
							Kind:      timeline.ItemApproval,
							Timestamp: now.Add(-30 * time.Second),
							Approval: &timeline.ApprovalItem{
								ApprovalID: "a1",
								ToolName:   "bash",
								Summary:    "go test ./session/...",
								WorkingDir: "/work/alpha",
								Status:     timeline.ApprovalPending,
							},
						},
					},
				},
			}, nil
		},
	})
	tt := ui.NewTester(func() {
		ui.OnCleanup(sb.Dispose)
		View(sb, nil, Options{
			Now: func() time.Time { return now },
		})
	}, 640, 720)
	defer tt.Close()

	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("Verify restore") }, "session rendered")

	// Collapse project first, then emit awaiting_approval -> global count still visible.
	if err := tt.Click("alpha"); err != nil {
		t.Fatalf("collapse alpha: %v", err)
	}
	ap := runner.SessionStatus{SessionID: "s1", State: runner.StateAwaitingApproval, PendingApprovals: 1}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s1", Status: &ap})
	waitFrame(t, tt, time.Second, func() bool { return sb.PendingCount.Get() == 1 && tt.HasText("待审批") }, "pending count updated")

	if err := tt.Click("待处理 1"); err != nil {
		t.Fatalf("open pending modal: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("待审批操作") && tt.HasText("go test ./session/...")
	}, "pending modal lists approval")

	if err := tt.Click("Verify restore bash"); err != nil {
		t.Fatalf("click pending approval item: %v", err)
	}
	tt.Frame()
	if openedID != "s1" || sb.PendingOpen.Peek() {
		t.Fatalf("expected jump to s1 and modal closed, got id=%q open=%v", openedID, sb.PendingOpen.Peek())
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

	// Mark running -> shows spinner & blocks confirm delete.
	st := runner.SessionStatus{SessionID: "s1", State: runner.StateRunning}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s1", Status: &st})
	waitFrame(t, tt, time.Second, func() bool { return sb.IsSessionBusyPeek("s1") }, "s1 marked running")
	target := fp.groups[0].Sessions[0]
	sb.ConfirmDelete(&target)
	tt.Frame()
	fr.mu.Lock()
	delWhileBusy := len(fr.deleteCalls)
	fr.mu.Unlock()
	if delWhileBusy != 0 {
		t.Fatal("must not delete while session is running")
	}

	// Return to idle -> delete confirm dialog shows project + irreversible warning.
	idle := runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}
	fr.emitGlobal(runner.GlobalEvent{SessionID: "s1", Status: &idle})
	waitFrame(t, tt, time.Second, func() bool { return !sb.IsSessionBusyPeek("s1") }, "s1 idle")

	sb.DeleteTarget.Set(&target)
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("取消") && tt.HasText("删除") && tt.HasText("项目：alpha · 将删除磁盘上的会话记录，无法恢复。")
	}, "delete alert dialog open")
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	tt.Frame()
	fr.mu.Lock()
	delAfterCancel := len(fr.deleteCalls)
	fr.mu.Unlock()
	if delAfterCancel != 0 {
		t.Fatalf("expected 0 deletes after cancel, got %d", delAfterCancel)
	}

	// Open again and confirm delete.
	sb.DeleteTarget.Set(&target)
	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("删除") }, "delete alert dialog reopened")
	if err := tt.Click("删除"); err != nil {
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

func TestSidebarMissingCwdDialogBranchesAndFallbackPath(t *testing.T) {
	fr := &stubRunner{}
	fp := &stubProjects{}
	var openedID string
	var openedOpts runner.OpenOptions
	homeDir, _ := os.UserHomeDir()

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
		})
	}, 640, 640)
	defer tt.Close()

	// Cancel branch shows BOTH original and fallback paths.
	sb.ShowMissingCwd("old-1", &session.MissingCwdError{SessionID: "old-1", OriginalCwd: "/deleted/repo"})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("/deleted/repo") && tt.HasText("继续打开将回退至") && (homeDir == "" || tt.HasText(homeDir))
	}, "missing cwd modal shows both original and fallback paths")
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
	waitFrame(t, tt, time.Second, func() bool { return tt.HasText("选择其他目录分叉…") }, "modal open for fork")
	if err := tt.Click("选择其他目录分叉…"); err != nil {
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
