package state

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type stubFullAppRunner struct {
	mu         sync.Mutex
	deleted    []string
	deleteDone chan string
	globalSubs []func(runner.GlobalEvent)
}

func (r *stubFullAppRunner) OpenSession(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}
func (r *stubFullAppRunner) Snapshot(string) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}
func (r *stubFullAppRunner) ReloadSession(_ context.Context, sid string) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}
func (r *stubFullAppRunner) ResolveApproval(string, string, agent.ApprovalDecision) error { return nil }
func (r *stubFullAppRunner) Subscribe(string, func(runner.SessionEvent)) func()           { return func() {} }
func (r *stubFullAppRunner) SubscribeSnapshot(sid string, _ func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, func() {}, nil
}
func (r *stubFullAppRunner) SetPinnedSession(string) {}
func (r *stubFullAppRunner) CreateSession(_ context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: "created", Cwd: opts.Cwd, Model: opts.Model, Provider: opts.Provider}, nil
}
func (r *stubFullAppRunner) DeleteSession(_ context.Context, sid string) error {
	r.mu.Lock()
	r.deleted = append(r.deleted, sid)
	ch := r.deleteDone
	r.mu.Unlock()
	if ch != nil {
		ch <- sid
	}
	return nil
}
func (r *stubFullAppRunner) SubscribeGlobal(fn func(runner.GlobalEvent)) func() {
	r.mu.Lock()
	r.globalSubs = append(r.globalSubs, fn)
	r.mu.Unlock()
	return func() {}
}
func (r *stubFullAppRunner) ActiveStatuses() map[string]runner.SessionStatus            { return nil }
func (r *stubFullAppRunner) Send(context.Context, string, runner.SendRequest) error     { return nil }
func (r *stubFullAppRunner) Steer(context.Context, string, runner.SendRequest) error    { return nil }
func (r *stubFullAppRunner) FollowUp(context.Context, string, runner.SendRequest) error { return nil }
func (r *stubFullAppRunner) Abort(string) error                                         { return nil }
func (r *stubFullAppRunner) SetModel(context.Context, string, string, ...agent.SetModelOption) error {
	return nil
}
func (r *stubFullAppRunner) SetThinkingLevel(context.Context, string, string) error { return nil }
func (r *stubFullAppRunner) Compact(context.Context, string, string) (*agent.CompactionResult, error) {
	return &agent.CompactionResult{}, nil
}

func TestAppStoreDeleteInactiveSessionClearsDraftAttachmentsAndLateDecode(t *testing.T) {
	fr := &stubFullAppRunner{deleteDone: make(chan string, 1)}
	fp := &fakeSidebarProjects{}
	app := NewAppStore(fr, fp, config.NewCatalog(nil))

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Populate session A with draft and an in-flight image decode.
	app.Chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "A",
		Status:    runner.SessionStatus{SessionID: "A", State: runner.StateIdle},
	})
	app.Composer.Draft.Set("draft A")
	app.Composer.AddImageBytes("a.png", "image/png", testPNGBytes(t))

	// Switch to B, then delete inactive session A via Sidebar.
	app.Chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "B",
		Status:    runner.SessionStatus{SessionID: "B", State: runner.StateIdle},
	})
	app.Sidebar.ConfirmDelete(&session.Summary{ID: "A"})
	<-fr.deleteDone

	waitFor(t, tt, time.Second, func() bool {
		return app.Composer.deletedSessions["A"] && app.Composer.reservedSlotsBySession["A"] == 0
	}, "inactive session A cleaned up after delete")

	// Give any late decode goroutine time to flush and assert A stays absent.
	time.Sleep(20 * time.Millisecond)
	tt.Frame()

	if _, exists := app.Composer.draftsBySession["A"]; exists {
		t.Fatal("expected deleted session A draft removed")
	}
	if _, exists := app.Composer.attachmentsBySession["A"]; exists {
		t.Fatal("expected deleted session A attachments removed and late decode dropped")
	}
	if app.Sidebar.ActiveSessionID.Peek() != "B" {
		t.Fatalf("expected active session B untouched, got %q", app.Sidebar.ActiveSessionID.Peek())
	}
}
