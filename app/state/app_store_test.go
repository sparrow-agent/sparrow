package state

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	coresettings "github.com/sparrow-agent/sparrow/core/settings"
	"github.com/sparrow-agent/sparrow/core/timeline"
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
func (r *stubFullAppRunner) SwitchBranch(_ context.Context, sid, targetLeafID string, _ bool) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, LeafID: targetLeafID, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}
func (r *stubFullAppRunner) EditFromEntry(context.Context, string, string, runner.SendRequest, bool) error {
	return nil
}
func (r *stubFullAppRunner) ForkSession(_ context.Context, sid, _ string, opts session.ForkOptions) (*session.Summary, error) {
	return &session.Summary{ID: "forked-" + sid, Cwd: opts.Cwd, Title: opts.Title}, nil
}
func (r *stubFullAppRunner) ExportSessionToFile(context.Context, string, string, session.ExportOptions) error {
	return nil
}
func (r *stubFullAppRunner) ResolveApproval(string, string, agent.ApprovalDecision) error { return nil }
func (r *stubFullAppRunner) Subscribe(string, func(runner.SessionEvent)) func()           { return func() {} }
func (r *stubFullAppRunner) SubscribeSnapshot(sid string, _ func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, func() {}, nil
}
func (r *stubFullAppRunner) UnpinOwner(string)         {}
func (r *stubFullAppRunner) PinSession(string, string) {}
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

type interleavedConfigRunner struct {
	stubFullAppRunner
	mu         sync.Mutex
	subs       map[string][]func(runner.SessionEvent)
	openSnap   map[string]*runner.SessionSnapshot
	setModelFn func(ctx context.Context, sid, model string, opts ...agent.SetModelOption) error
	onPin      func(sid string)
}

func newInterleavedConfigRunner() *interleavedConfigRunner {
	return &interleavedConfigRunner{
		subs:     make(map[string][]func(runner.SessionEvent)),
		openSnap: make(map[string]*runner.SessionSnapshot),
	}
}

func (r *interleavedConfigRunner) OpenSession(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
	r.mu.Lock()
	snap := r.openSnap[sid]
	r.mu.Unlock()
	if snap == nil {
		return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
	}
	return snap, nil
}

func (r *interleavedConfigRunner) SubscribeSnapshot(sid string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	r.mu.Lock()
	r.subs[sid] = append(r.subs[sid], fn)
	snap := r.openSnap[sid]
	r.mu.Unlock()
	return snap, func() {}, nil
}

func (r *interleavedConfigRunner) UnpinOwner(string) {}
func (r *interleavedConfigRunner) PinSession(_ string, sid string) {
	if r.onPin != nil {
		r.onPin(sid)
	}
}

func (r *interleavedConfigRunner) SetModel(ctx context.Context, sid, model string, opts ...agent.SetModelOption) error {
	if r.setModelFn != nil {
		return r.setModelFn(ctx, sid, model, opts...)
	}
	return nil
}

func (r *interleavedConfigRunner) emitStatus(ev runner.SessionEvent) {
	r.mu.Lock()
	fns := slices.Clone(r.subs[ev.SessionID])
	r.mu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn(ev)
		}
	}
}

// Regression test for PR #5 Round 2 P1: SetModel completing between S's
// commitSession (stale gw-a snapshot) and flush must converge UI/provider/picker to gw-b.
func TestAppStoreSetModelCompletionDuringSnapshotCommitWindow(t *testing.T) {
	fr := newInterleavedConfigRunner()
	fr.openSnap["S"] = &runner.SessionSnapshot{
		SessionID: "S",
		Model:     "gpt-4o",
		Provider:  "gw-a",
		Epoch:     1,
		Seq:       1,
		Status:    runner.SessionStatus{SessionID: "S", State: runner.StateIdle, Model: "gpt-4o", Provider: "gw-a"},
	}
	fr.openSnap["T"] = &runner.SessionSnapshot{
		SessionID: "T",
		Model:     "gpt-4o",
		Provider:  "gw-a",
		Epoch:     2,
		Seq:       1,
		Status:    runner.SessionStatus{SessionID: "T", State: runner.StateIdle, Model: "gpt-4o", Provider: "gw-a"},
	}

	modelStarted := make(chan struct{}, 1)
	modelRelease := make(chan struct{})
	fr.setModelFn = func(_ context.Context, sid, model string, _ ...agent.SetModelOption) error {
		modelStarted <- struct{}{}
		<-modelRelease
		// Runner emits authoritative status with Provider=gw-b and Seq=2.
		st := runner.SessionStatus{SessionID: sid, State: runner.StateIdle, Model: model, Provider: "gw-b"}
		fr.emitStatus(runner.SessionEvent{SessionID: sid, Epoch: 1, Seq: 2, Kind: runner.SessionEventStatus, Status: &st})
		return nil
	}

	pinReopenEntered := make(chan struct{}, 1)
	pinReopenRelease := make(chan struct{})
	var reopenIntercept sync.Mutex
	interceptReopen := false
	fr.onPin = func(sid string) {
		reopenIntercept.Lock()
		doBlock := interceptReopen && sid == "S"
		reopenIntercept.Unlock()
		if doBlock {
			pinReopenEntered <- struct{}{}
			<-pinReopenRelease
		}
	}

	catalog := config.NewCatalog([]config.ModelEntry{
		{ID: "gpt-4o", Label: "GPT-4o", Provider: "gw-a"},
		{ID: "gpt-4o", Label: "GPT-4o", Provider: "gw-b"},
	})
	app := NewAppStore(fr, &fakeSidebarProjects{}, catalog)

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Initial bind of S on gw-a.
	app.Chat.ApplySnapshot(fr.openSnap["S"])

	// Start switching S from gw-a -> gw-b (blocks inside SetModel).
	app.Composer.SelectedModel.Set("GPT-4o (gw-b)")
	app.Composer.ApplySelectedModel()
	<-modelStarted

	// Switch to T, then re-open S with stale gw-a snapshot, pausing inside PinSession.
	app.Chat.ApplySnapshot(fr.openSnap["T"])
	reopenIntercept.Lock()
	interceptReopen = true
	reopenIntercept.Unlock()
	app.Chat.OpenAndBind("S", runner.OpenOptions{})
	<-pinReopenEntered

	// Complete SetModel (emits authoritative gw-b status event & runs endConfigUpdate) BEFORE stale snapshot flushes.
	close(modelRelease)
	waitFor(t, tt, time.Second, func() bool {
		return !app.Composer.configPendingBySession["S"]
	}, "SetModel callback cleared pending flag before flush")

	// Now allow stale snapshot flush to proceed.
	close(pinReopenRelease)
	waitFor(t, tt, time.Second, func() bool {
		return app.Chat.SessionID.Peek() == "S" && app.Chat.Provider.Peek() == "gw-b"
	}, "S converged to authoritative gw-b provider after flush")

	if got := app.Composer.SelectedModel.Peek(); got != "GPT-4o (gw-b)" {
		t.Fatalf("expected picker converged to GPT-4o (gw-b), got %q", got)
	}
	if app.Composer.ConfigPending.Peek() {
		t.Fatal("expected ConfigPending=false after convergence")
	}
}

type draftFirstRunner struct {
	interleavedConfigRunner
	createCalls []runner.CreateOptions
	sendCalls   []struct {
		sid string
		req runner.SendRequest
	}
	createFn func(ctx context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error)
	sendFn   func(ctx context.Context, sid string, req runner.SendRequest) error
}

func (r *draftFirstRunner) CreateSession(ctx context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
	r.mu.Lock()
	r.createCalls = append(r.createCalls, opts)
	fn := r.createFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	snap := &runner.SessionSnapshot{
		SessionID:     "auto-1",
		Cwd:           opts.Cwd,
		Model:         opts.Model,
		Provider:      opts.Provider,
		ThinkingLevel: opts.ThinkingLevel,
		Status:        runner.SessionStatus{SessionID: "auto-1", State: runner.StateIdle, Model: opts.Model, Provider: opts.Provider, ThinkingLevel: opts.ThinkingLevel},
	}
	r.mu.Lock()
	r.openSnap[snap.SessionID] = snap
	r.mu.Unlock()
	return snap, nil
}

func (r *draftFirstRunner) Send(ctx context.Context, sid string, req runner.SendRequest) error {
	r.mu.Lock()
	r.sendCalls = append(r.sendCalls, struct {
		sid string
		req runner.SendRequest
	}{sid: sid, req: req})
	fn := r.sendFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid, req)
	}
	return nil
}

func TestAppStoreDraftFirstAutoCreatesAndSends(t *testing.T) {
	t.Run("success creates session with chosen model/provider/thinking and sends", func(t *testing.T) {
		fr := &draftFirstRunner{interleavedConfigRunner: *newInterleavedConfigRunner()}
		fp := &fakeSidebarProjects{
			groups: []projects.ProjectView{
				{Cwd: "/work/recent", Name: "recent", Exists: true},
			},
		}
		models := []config.ModelEntry{
			{ID: "gpt-4o", Label: "GPT-4o", Provider: "gw-a", ThinkingLevel: "low"},
			{ID: "gpt-4o", Label: "GPT-4o", Provider: "gw-b", ThinkingLevel: "high"},
		}
		appCfg := config.Config{Model: "gpt-4o", Provider: "gw-a", Models: models}
		app := NewAppStoreWithConfig(fr, fp, appCfg, config.NewCatalog(models))

		tt := ui.NewTester(func() {
			app.Bind(ui.Current())
			ui.OnCleanup(app.Dispose)
		}, 600, 400)
		defer tt.Close()

		waitFor(t, tt, time.Second, func() bool {
			return app.Composer.DraftCwd.Peek() == "/work/recent"
		}, "DraftCwd seeded from first existing project")

		// Pick non-default model/provider and explicit thinking level while no session is open.
		app.Composer.SelectedModel.Set("GPT-4o (gw-b)")
		app.Composer.SelectedThinking.Set("off")
		app.Composer.Draft.Set("hello from cold launch")
		app.Composer.SubmitSend()

		waitFor(t, tt, time.Second, func() bool {
			return app.Chat.SessionID.Peek() == "auto-1"
		}, "new session auto-created and bound")

		fr.mu.Lock()
		defer fr.mu.Unlock()
		if len(fr.createCalls) != 1 {
			t.Fatalf("expected 1 CreateSession call, got %d", len(fr.createCalls))
		}
		got := fr.createCalls[0]
		if got.Cwd != "/work/recent" || got.Model != "gpt-4o" || got.Provider != "gw-b" || got.ThinkingLevel != "off" {
			t.Fatalf("unexpected CreateOptions: %+v", got)
		}
		if len(fr.sendCalls) != 1 || fr.sendCalls[0].sid != "auto-1" || fr.sendCalls[0].req.Text != "hello from cold launch" {
			t.Fatalf("unexpected Send calls: %+v", fr.sendCalls)
		}
		if app.Composer.Draft.Peek() != "" {
			t.Fatalf("expected draft cleared after successful send, got %q", app.Composer.Draft.Peek())
		}
		if len(fp.registered) == 0 || fp.registered[0] != "/work/recent" {
			t.Fatalf("expected project registered, got %v", fp.registered)
		}
	})

	t.Run("send failure preserves draft on newly created session for retry", func(t *testing.T) {
		fr := &draftFirstRunner{
			interleavedConfigRunner: *newInterleavedConfigRunner(),
			sendFn: func(context.Context, string, runner.SendRequest) error {
				return errors.New("network error")
			},
		}
		fp := &fakeSidebarProjects{
			groups: []projects.ProjectView{{Cwd: "/work/recent", Name: "recent", Exists: true}},
		}
		models := []config.ModelEntry{{ID: "k3.2-flash", Provider: "kimi-coding"}}
		app := NewAppStoreWithConfig(fr, fp, config.Config{Model: "k3.2-flash", Models: models}, config.NewCatalog(models))

		tt := ui.NewTester(func() {
			app.Bind(ui.Current())
			ui.OnCleanup(app.Dispose)
		}, 600, 400)
		defer tt.Close()

		waitFor(t, tt, time.Second, func() bool {
			return app.Composer.DraftCwd.Peek() == "/work/recent"
		}, "DraftCwd seeded")

		app.Composer.Draft.Set("retry me")
		app.Composer.SubmitSend()

		waitFor(t, tt, time.Second, func() bool {
			return app.Chat.SessionID.Peek() == "auto-1" && app.Composer.ErrorMsg.Peek() != ""
		}, "session bound with error preserved")
		if app.Composer.Draft.Peek() != "retry me" {
			t.Fatalf("expected draft preserved for retry, got %q", app.Composer.Draft.Peek())
		}
	})

	t.Run("opening existing session while draft create is in flight keeps existing session", func(t *testing.T) {
		createEntered := make(chan struct{}, 1)
		createRelease := make(chan struct{})
		fr := &draftFirstRunner{
			interleavedConfigRunner: *newInterleavedConfigRunner(),
			createFn: func(_ context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
				createEntered <- struct{}{}
				<-createRelease
				return &runner.SessionSnapshot{
					SessionID: "late-draft",
					Cwd:       opts.Cwd,
					Model:     opts.Model,
					Status:    runner.SessionStatus{SessionID: "late-draft", State: runner.StateIdle},
				}, nil
			},
		}
		fr.openSnap["existing-b"] = &runner.SessionSnapshot{
			SessionID: "existing-b",
			Model:     "k3.2-flash",
			Status:    runner.SessionStatus{SessionID: "existing-b", State: runner.StateIdle},
		}
		fp := &fakeSidebarProjects{
			groups: []projects.ProjectView{{Cwd: "/work/recent", Name: "recent", Exists: true}},
		}
		models := []config.ModelEntry{{ID: "k3.2-flash", Provider: "kimi-coding"}}
		app := NewAppStoreWithConfig(fr, fp, config.Config{Model: "k3.2-flash", Models: models}, config.NewCatalog(models))

		tt := ui.NewTester(func() {
			app.Bind(ui.Current())
			ui.OnCleanup(app.Dispose)
		}, 600, 400)
		defer tt.Close()

		waitFor(t, tt, time.Second, func() bool {
			return app.Composer.DraftCwd.Peek() == "/work/recent"
		}, "DraftCwd seeded")

		app.Composer.Draft.Set("draft prompt")
		app.Composer.SubmitSend()
		<-createEntered

		app.Sidebar.OpenSession("existing-b")
		waitFor(t, tt, time.Second, func() bool {
			return app.Chat.SessionID.Peek() == "existing-b"
		}, "existing session B opened")

		close(createRelease)
		waitFor(t, tt, time.Second, func() bool {
			fr.mu.Lock()
			defer fr.mu.Unlock()
			return len(fr.sendCalls) == 1
		}, "background draft send finished")
		tt.Frame()

		if app.Chat.SessionID.Peek() != "existing-b" {
			t.Fatalf("expected existing-b to stay active, got %q", app.Chat.SessionID.Peek())
		}
	})
}

type deleteEmittingRunner struct {
	draftFirstRunner
}

func (r *deleteEmittingRunner) DeleteSession(_ context.Context, sid string) error {
	r.mu.Lock()
	r.deleted = append(r.deleted, sid)
	subs := slices.Clone(r.subs[sid])
	delete(r.openSnap, sid)
	ch := r.deleteDone
	r.mu.Unlock()
	for _, fn := range subs {
		if fn != nil {
			fn(runner.SessionEvent{SessionID: sid, Kind: runner.SessionEventDeleted})
		}
	}
	if ch != nil {
		ch <- sid
	}
	return nil
}

func TestAppStoreDeleteActiveSessionRestoresColdLaunchDraft(t *testing.T) {
	fr := &deleteEmittingRunner{
		draftFirstRunner: draftFirstRunner{
			interleavedConfigRunner: *newInterleavedConfigRunner(),
		},
	}
	fr.deleteDone = make(chan string, 2)
	fr.openSnap["sB"] = &runner.SessionSnapshot{
		SessionID: "sB",
		Model:     "k3.2-flash",
		Status:    runner.SessionStatus{SessionID: "sB", State: runner.StateIdle},
	}
	fr.openSnap["sC"] = &runner.SessionSnapshot{
		SessionID: "sC",
		Model:     "k3.2-flash",
		Status:    runner.SessionStatus{SessionID: "sC", State: runner.StateIdle},
	}

	fp := &fakeSidebarProjects{}
	app := NewAppStore(fr, fp, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Enter draft and attachment on cold launch ("").
	app.Composer.Draft.Set("cold prompt")
	app.Composer.AddImageBytes("draft.png", "image/png", testPNGBytes(t))
	waitFor(t, tt, time.Second, func() bool {
		return len(app.Composer.Attachments.Peek()) == 1
	}, "cold attachment ready")

	// Open session sB.
	app.Chat.OpenAndBind("sB", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool {
		return app.Chat.SessionID.Peek() == "sB"
	}, "sB opened")
	if app.Composer.Draft.Peek() != "" || len(app.Composer.Attachments.Peek()) != 0 {
		t.Fatalf("expected empty draft/attachments for sB, got draft=%q atts=%d", app.Composer.Draft.Peek(), len(app.Composer.Attachments.Peek()))
	}

	// Delete active session sB via the real Sidebar delete flow.
	app.Sidebar.ConfirmDelete(&session.Summary{ID: "sB"})
	<-fr.deleteDone
	waitFor(t, tt, time.Second, func() bool {
		return app.Chat.SessionID.Peek() == ""
	}, "returned to empty state after deleting sB")
	if app.Composer.Draft.Peek() != "cold prompt" {
		t.Fatalf("expected cold prompt restored after deleting sB, got %q", app.Composer.Draft.Peek())
	}
	if atts := app.Composer.Attachments.Peek(); len(atts) != 1 || atts[0].Name != "draft.png" {
		t.Fatalf("expected draft.png restored after deleting sB, got %+v", atts)
	}

	// Open sC and delete sC -> cold draft must still survive (not overwritten with "").
	app.Chat.OpenAndBind("sC", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool {
		return app.Chat.SessionID.Peek() == "sC"
	}, "sC opened")
	if app.Composer.Draft.Peek() != "" || len(app.Composer.Attachments.Peek()) != 0 {
		t.Fatalf("expected empty draft/attachments for sC, got draft=%q atts=%d", app.Composer.Draft.Peek(), len(app.Composer.Attachments.Peek()))
	}

	app.Sidebar.ConfirmDelete(&session.Summary{ID: "sC"})
	<-fr.deleteDone
	waitFor(t, tt, time.Second, func() bool {
		return app.Chat.SessionID.Peek() == ""
	}, "returned to empty state after deleting sC")
	if app.Composer.Draft.Peek() != "cold prompt" {
		t.Fatalf("expected cold prompt preserved after sC cycle, got %q", app.Composer.Draft.Peek())
	}
	if atts := app.Composer.Attachments.Peek(); len(atts) != 1 || atts[0].Name != "draft.png" {
		t.Fatalf("expected draft.png preserved after sC cycle, got %+v", atts)
	}
}

func TestSubmitDraftMigratesInFlightAttachmentDecodes(t *testing.T) {
	cases := []struct {
		name    string
		sendErr error
	}{
		{name: "send success migrates pending decode to new session", sendErr: nil},
		{name: "send failure migrates pending decode to new session", sendErr: errors.New("boom")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decodeEntered := make(chan struct{}, 1)
			decodeRelease := make(chan struct{})

			fr := &draftFirstRunner{
				interleavedConfigRunner: *newInterleavedConfigRunner(),
			}
			if tc.sendErr != nil {
				fr.sendFn = func(context.Context, string, runner.SendRequest) error {
					return tc.sendErr
				}
			}
			fp := &fakeSidebarProjects{
				groups: []projects.ProjectView{{Cwd: "/work/recent", Name: "recent", Exists: true}},
			}
			models := []config.ModelEntry{{ID: "k3.2-flash", Provider: "kimi-coding"}}
			app := NewAppStoreWithConfig(fr, fp, config.Config{Model: "k3.2-flash", Models: models}, config.NewCatalog(models))
			app.Composer.decodeThumbFn = func(raw []byte, maxSide int) (ui.ImageSource, error) {
				decodeEntered <- struct{}{}
				<-decodeRelease
				return ui.DecodeBitmapScaled(raw, maxSide)
			}

			tt := ui.NewTester(func() {
				app.Bind(ui.Current())
				ui.OnCleanup(app.Dispose)
			}, 600, 400)
			defer tt.Close()

			waitFor(t, tt, time.Second, func() bool {
				return app.Composer.DraftCwd.Peek() == "/work/recent"
			}, "DraftCwd seeded")

			app.Composer.Draft.Set("first message")
			app.Composer.AddImageBytes("late.png", "image/png", testPNGBytes(t))
			<-decodeEntered

			app.Composer.SubmitSend()
			waitFor(t, tt, time.Second, func() bool {
				return app.Chat.SessionID.Peek() == "auto-1"
			}, "auto-1 created and bound while decode is still blocked")

			if app.Composer.reservedSlotsBySession[""] != 0 {
				t.Fatalf("expected cold-draft reserved slot migrated away, got %d", app.Composer.reservedSlotsBySession[""])
			}

			close(decodeRelease)
			waitFor(t, tt, time.Second, func() bool {
				return len(app.Composer.Attachments.Peek()) == 1 && app.Composer.reservedSlotsBySession["auto-1"] == 0
			}, "late decode landed on auto-1 and released slot")

			atts := app.Composer.Attachments.Peek()
			if atts[0].Name != "late.png" {
				t.Fatalf("expected late.png on auto-1, got %+v", atts)
			}
			if len(app.Composer.attachmentsBySession[""]) != 0 {
				t.Fatalf("expected no leaked attachments in empty slot, got %+v", app.Composer.attachmentsBySession[""])
			}
			if tc.sendErr != nil && app.Composer.Draft.Peek() != "first message" {
				t.Fatalf("expected draft preserved on send failure, got %q", app.Composer.Draft.Peek())
			}
		})
	}
}

func TestAppStoreStartNewDraftInvalidatesInFlightCreate(t *testing.T) {
	createEntered := make(chan struct{}, 1)
	createRelease := make(chan struct{})
	fr := &draftFirstRunner{
		interleavedConfigRunner: *newInterleavedConfigRunner(),
		createFn: func(_ context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
			createEntered <- struct{}{}
			<-createRelease
			return &runner.SessionSnapshot{
				SessionID: "stale-created",
				Cwd:       opts.Cwd,
				Model:     opts.Model,
				Status:    runner.SessionStatus{SessionID: "stale-created", State: runner.StateIdle},
			}, nil
		},
	}
	fp := &fakeSidebarProjects{
		groups: []projects.ProjectView{{Cwd: "/work/recent", Name: "recent", Exists: true}},
	}
	models := []config.ModelEntry{{ID: "k3.2-flash", Provider: "kimi-coding"}}
	app := NewAppStoreWithConfig(fr, fp, config.Config{Model: "k3.2-flash", Models: models}, config.NewCatalog(models))

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	waitFor(t, tt, time.Second, func() bool {
		return app.Composer.DraftCwd.Peek() == "/work/recent"
	}, "DraftCwd seeded")

	// Trigger project-level session creation (blocked on channel).
	app.Sidebar.NewSessionInCwd("/work/recent")
	<-createEntered

	// User switches to a new draft via Cmd+N and starts typing before create returns.
	app.StartNewDraft()
	app.Composer.Draft.Set("keep my new draft")

	// Release stale create callback: MUST NOT hijack the draft screen or overwrite draft.
	close(createRelease)
	time.Sleep(40 * time.Millisecond)
	tt.Frame()

	if app.Chat.SessionID.Peek() != "" {
		t.Fatalf("stale CreateSession must not hijack StartNewDraft, got SessionID=%q", app.Chat.SessionID.Peek())
	}
	if app.Composer.Draft.Peek() != "keep my new draft" {
		t.Fatalf("expected new draft preserved, got %q", app.Composer.Draft.Peek())
	}
}

func TestAppStorePendingApprovalTargetSpecificAndClearedOnCancel(t *testing.T) {
	fr := &draftFirstRunner{interleavedConfigRunner: *newInterleavedConfigRunner()}
	fp := &fakeSidebarProjects{}
	models := []config.ModelEntry{{ID: "k3.2-flash", Provider: "kimi-coding"}}
	app := NewAppStoreWithConfig(fr, fp, config.Config{Model: "k3.2-flash", Models: models}, config.NewCatalog(models))

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	app.Chat.RequestScrollToApprovalID("sess-B", "ap-2", true)
	if _, ok := app.Chat.ConsumePendingApprovalTarget("sess-A"); ok {
		t.Fatal("must not consume target meant for sess-B when opening sess-A")
	}
	req, ok := app.Chat.ConsumePendingApprovalTarget("sess-B")
	if !ok || req.ApprovalID != "ap-2" {
		t.Fatalf("expected target ap-2 for sess-B, got ok=%v req=%+v", ok, req)
	}

	// CancelPendingOpen clears deferred target.
	app.Chat.RequestScrollToApprovalID("sess-C", "ap-3", true)
	app.Chat.CancelPendingOpen()
	if _, ok := app.Chat.ConsumePendingApprovalTarget("sess-C"); ok {
		t.Fatal("expected deferred target cleared by CancelPendingOpen")
	}
}

type approvalOpenRunner struct {
	stubFullAppRunner
	mu       sync.Mutex
	openFn   func(ctx context.Context, sid string, opts runner.OpenOptions) (*runner.SessionSnapshot, error)
	subSnaps map[string]*runner.SessionSnapshot
}

func (r *approvalOpenRunner) OpenSession(ctx context.Context, sid string, opts runner.OpenOptions) (*runner.SessionSnapshot, error) {
	if r.openFn != nil {
		return r.openFn(ctx, sid, opts)
	}
	r.mu.Lock()
	snap := r.subSnaps[sid]
	r.mu.Unlock()
	if snap != nil {
		return snap, nil
	}
	return r.stubFullAppRunner.OpenSession(ctx, sid, opts)
}

func (r *approvalOpenRunner) SubscribeSnapshot(sid string, _ func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	r.mu.Lock()
	snap := r.subSnaps[sid]
	r.mu.Unlock()
	if snap == nil {
		return nil, nil, runner.ErrSessionNotOpen
	}
	return snap, func() {}, nil
}

func TestWorkNavigationIndependentOfSettingsDraft(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: config.NewMemoryStore(config.Config{Model: "orig-model"}),
		Credentials: config.NewMemoryCredentialManager(),
		TrustMgr:    trust.NewMemoryManager(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	fr := newInterleavedConfigRunner()
	fp := &fakeSidebarProjects{
		groups: []projects.ProjectView{{Cwd: "/work/recent", Name: "recent", Exists: true}},
	}
	models := []config.ModelEntry{{ID: "orig-model", Provider: "kimi-coding"}}
	app := NewAppStoreWithSettings(fr, fp, config.Config{Model: "orig-model", Models: models}, config.NewCatalog(models), svc)

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	editor := NewSettingsState(svc)
	defer editor.Dispose()
	editor.DefaultModel.Set("dirty-model")
	app.Sidebar.opts.OnSessionCreated(&runner.SessionSnapshot{
		SessionID: "inflight-created",
		Status:    runner.SessionStatus{SessionID: "inflight-created", State: runner.StateIdle},
	})
	app.StartNewDraft()
	if editor.PendingLeave.Peek() || editor.DefaultModel.Peek() != "dirty-model" || app.Chat.SessionID.Peek() != "" {
		t.Fatal("work navigation affected the independent editor")
	}
}

func TestAppStoreOpenAndScrollToApprovalAcrossSessionsAndFailureIsolation(t *testing.T) {
	failC := make(chan struct{})
	enteredC := make(chan struct{}, 1)
	ar := &approvalOpenRunner{
		subSnaps: map[string]*runner.SessionSnapshot{
			"sess-A": {
				SessionID: "sess-A",
				Status:    runner.SessionStatus{SessionID: "sess-A", State: runner.StateIdle},
			},
			"sess-B": {
				SessionID: "sess-B",
				Status:    runner.SessionStatus{SessionID: "sess-B", State: runner.StateAwaitingApproval},
				Timeline: timeline.Snapshot{
					Items: []timeline.Item{
						{ID: "approval:ap-1", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap-1", Status: timeline.ApprovalPending}},
						{ID: "approval:ap-2", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap-2", Status: timeline.ApprovalPending}},
					},
				},
			},
			"sess-D": {
				SessionID: "sess-D",
				Status:    runner.SessionStatus{SessionID: "sess-D", State: runner.StateAwaitingApproval},
				Timeline: timeline.Snapshot{
					Items: []timeline.Item{
						{ID: "approval:ap-9", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap-9", Status: timeline.ApprovalPending}},
					},
				},
			},
		},
	}
	ar.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		if sid == "sess-C" {
			enteredC <- struct{}{}
			<-failC
			return nil, errors.New("boom C")
		}
		ar.mu.Lock()
		snap := ar.subSnaps[sid]
		ar.mu.Unlock()
		return snap, nil
	}

	app := NewAppStore(ar, &fakeSidebarProjects{}, config.NewCatalog(nil))
	var observedItems int
	var observedReq ApprovalScrollRequest
	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.Watch(app.Chat.ScrollToApproval.Get, func(req, _ ApprovalScrollRequest) {
			if req.Seq == 0 {
				return
			}
			observedReq = req
			observedItems = len(app.Chat.Items.Peek())
		})
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Start on sess-A, then open sess-B targeting ap-2 across sessions.
	app.Chat.BindExisting(ar.subSnaps["sess-A"])
	tt.Frame()
	app.Chat.OpenAndScrollToApproval("sess-B", "ap-2", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool {
		return observedReq.SessionID == "sess-B" && observedReq.ApprovalID == "ap-2"
	}, "scroll emitted for sess-B ap-2 after snapshot commit")
	if observedItems != 2 {
		t.Fatalf("expected Items committed before ScrollToApproval emitted, got %d items", observedItems)
	}

	// Start slow failing open on sess-C, supersede with sess-D ap-9; C's failure MUST NOT clear D's target.
	app.Chat.OpenAndScrollToApproval("sess-C", "ap-C", runner.OpenOptions{})
	<-enteredC
	app.Chat.OpenAndScrollToApproval("sess-D", "ap-9", runner.OpenOptions{})
	close(failC)
	waitFor(t, tt, time.Second, func() bool {
		return observedReq.SessionID == "sess-D" && observedReq.ApprovalID == "ap-9"
	}, "sess-D scroll target survived stale sess-C failure")
}

func TestAppStorePendingApprovalOnActiveCancelsInFlightOpen(t *testing.T) {
	openBEntered := make(chan struct{}, 1)
	openBRelease := make(chan struct{})
	snapA := &runner.SessionSnapshot{
		SessionID: "sess-A",
		Status:    runner.SessionStatus{SessionID: "sess-A", State: runner.StateAwaitingApproval},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{ID: "approval:ap-1", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap-1", Status: timeline.ApprovalPending}},
				{ID: "approval:ap-2", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap-2", Status: timeline.ApprovalPending}},
			},
		},
	}
	snapB := &runner.SessionSnapshot{
		SessionID: "sess-B",
		Status:    runner.SessionStatus{SessionID: "sess-B", State: runner.StateIdle},
	}
	ar := &approvalOpenRunner{
		subSnaps: map[string]*runner.SessionSnapshot{
			"sess-A": snapA,
			"sess-B": snapB,
		},
	}
	ar.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		if sid == "sess-B" {
			openBEntered <- struct{}{}
			<-openBRelease
			return snapB, nil
		}
		return snapA, nil
	}

	app := NewAppStore(ar, &fakeSidebarProjects{}, config.NewCatalog(nil))
	var observedReq ApprovalScrollRequest
	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.Watch(app.Chat.ScrollToApproval.Get, func(req, _ ApprovalScrollRequest) {
			if req.Seq != 0 {
				observedReq = req
			}
		})
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Start on sess-A (both active and displayed).
	app.Chat.BindExisting(snapA)
	tt.Frame()

	// Begin slow open for sess-B, then click pending approval ap-2 on currently displayed sess-A.
	app.Sidebar.OpenSession("sess-B")
	<-openBEntered
	app.Sidebar.OpenPendingApproval("sess-A", "ap-2")
	tt.Frame()

	// Release slow sess-B open: MUST NOT hijack sess-A.
	close(openBRelease)
	time.Sleep(40 * time.Millisecond)
	tt.Frame()

	if got := app.Chat.SessionID.Peek(); got != "sess-A" {
		t.Fatalf("stale OpenSession(sess-B) hijacked sess-A, got %q", got)
	}
	if observedReq.SessionID != "sess-A" || observedReq.ApprovalID != "ap-2" {
		t.Fatalf("expected scroll to sess-A ap-2, got %+v", observedReq)
	}

	// Simulate backend-committed but not-yet-flushed switch to sess-B (SessionID.Peek still "sess-A").
	app.Chat.bufMu.Lock()
	app.Chat.activeSessionID = "sess-B"
	app.Chat.sessionGen++
	app.Chat.bufMu.Unlock()

	app.Sidebar.OpenPendingApproval("sess-A", "ap-1")
	waitFor(t, tt, time.Second, func() bool {
		return observedReq.SessionID == "sess-A" && observedReq.ApprovalID == "ap-1" && observedReq.FromSnapshot
	}, "re-opened sess-A via snapshot when activeSessionID diverged from displayedSessionID")
}

func TestNewWorkspaceReplaysSettingsBeforeBind(t *testing.T) {
	models := []config.ModelEntry{{ID: "old", Provider: "p"}, {ID: "saved", Provider: "p"}, {ID: "latest", Provider: "p"}}
	cfg := config.Config{Models: models, Model: "old", Provider: "p"}
	svc, err := coresettings.NewService(coresettings.Options{ConfigStore: config.NewMemoryStore(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	save := func(id string) {
		cfg.Model = id
		if _, err := svc.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
	}
	stale := cfg
	save("saved")
	a := NewAppStoreWithSettings(&stubFullAppRunner{}, nil, stale, config.NewCatalog(models), svc)
	save("latest")
	b := NewAppStoreWithSettings(&stubFullAppRunner{}, nil, stale, config.NewCatalog(models), svc)
	tt := ui.NewTester(func() {
		for _, app := range []*AppStore{a, b} {
			app.Bind(ui.Current())
			ui.OnCleanup(app.Dispose)
		}
	}, 600, 400)
	defer tt.Close()
	for _, app := range []*AppStore{a, b} {
		waitFor(t, tt, time.Second, func() bool { sel, ok := app.Composer.DefaultNewSessionSelection(); return ok && sel.ID == "latest" }, "latest config")
	}
}

func TestFirstSendRacedByOtherWorkspace(t *testing.T) {
	for _, fail := range []bool{true, false} {
		t.Run(map[bool]string{true: "failure", false: "success"}[fail], func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			r := &draftFirstRunner{interleavedConfigRunner: *newInterleavedConfigRunner(), sendFn: func(ctx context.Context, _ string, _ runner.SendRequest) error {
				close(started)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
				}
				if fail {
					return errors.New("failed")
				}
				return nil
			}}
			models := []config.ModelEntry{{ID: "model", Provider: "p"}}
			makeStore := func() *AppStore {
				return NewAppStoreWithConfig(r, nil, config.Config{Model: "model", Models: models}, config.NewCatalog(models))
			}
			a, b := makeStore(), makeStore()
			a.CanBindCreated = func(id string) bool { return !b.Chat.OwnsSession(id) }
			tt := ui.NewTester(func() { a.Bind(ui.Current()); b.Bind(ui.Current()); ui.OnCleanup(a.Dispose); ui.OnCleanup(b.Dispose) }, 600, 400)
			defer tt.Close()
			a.Composer.SetDraftCwd("/work")
			a.Composer.Draft.Set("retry")
			a.Composer.SubmitSend()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("send did not start")
			}
			b.Chat.BindExisting(&runner.SessionSnapshot{SessionID: "auto-1"})
			want := "retry"
			if !fail {
				want = "remaining"
				a.Composer.Draft.Set(want)
			}
			a.Composer.Attachments.Set([]*ImageAttachment{{ID: "new"}})
			close(release)
			waitFor(t, tt, time.Second, func() bool { return !a.Composer.Submitting.Peek() }, "send finished")
			if a.Composer.Draft.Peek() != want || len(a.Composer.Attachments.Peek()) != 1 || a.Chat.OwnsSession("auto-1") || !b.Chat.OwnsSession("auto-1") {
				t.Fatal("draft or owner lost")
			}
		})
	}
}

func TestCreatedTreeChangedBeforeSend(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e := exec.Command("git", "init", "-q", dir).Run(); e != nil {
		t.Fatal(e)
	}
	list, e := loadTrees(t.Context(), dir)
	if e != nil {
		t.Fatal(e)
	}
	fr := &draftFirstRunner{interleavedConfigRunner: *newInterleavedConfigRunner(), createFn: func(context.Context, runner.CreateOptions) (*runner.SessionSnapshot, error) {
		if err := exec.Command("git", "-C", dir, "symbolic-ref", "HEAD", "refs/heads/changed").Run(); err != nil {
			return nil, err
		}
		return &runner.SessionSnapshot{SessionID: "published", Cwd: dir}, nil
	}}
	models := []config.ModelEntry{{ID: "gpt-4o", Provider: "gw-a"}}
	app := NewAppStoreWithConfig(fr, &fakeSidebarProjects{}, config.Config{Model: "gpt-4o", Provider: "gw-a", Models: models}, config.NewCatalog(models))
	tt := ui.NewTester(func() { app.Bind(ui.Current()); ui.OnCleanup(app.Dispose) }, 600, 400)
	defer tt.Close()
	tt.Frame()
	c := app.Composer
	c.SetTreeProject(&TreeTarget{List: list, Tree: list.Trees[0]})
	c.Draft.Set("keep")
	c.Attachments.Set([]*ImageAttachment{{ID: "image"}})
	c.SubmitSend()
	c.ConfirmDraftDirAndSend()
	waitFor(t, tt, 15*time.Second, func() bool { return strings.Contains(c.ErrorMsg.Peek(), "published") }, "published session recovery")
	if app.Chat.SessionID.Peek() != "" || c.Draft.Peek() != "keep" || len(c.Attachments.Peek()) != 1 || !c.TreePending || len(fr.sendCalls) != 0 {
		t.Fatal("draft consumed or session bound")
	}
}
