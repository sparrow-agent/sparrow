package state

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/core/compose"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type fakeComposerRunner struct {
	mu            sync.Mutex
	sendFn        func(ctx context.Context, sid string, req runner.SendRequest) error
	steerFn       func(ctx context.Context, sid string, req runner.SendRequest) error
	followUpFn    func(ctx context.Context, sid string, req runner.SendRequest) error
	abortFn       func(sid string) error
	setModelFn    func(ctx context.Context, sid, model string, opts ...agent.SetModelOption) error
	setThinkingFn func(ctx context.Context, sid, level string) error
	compactFn     func(ctx context.Context, sid, instructions string) (*agent.CompactionResult, error)

	sends []struct {
		sid string
		req runner.SendRequest
	}
	steers []struct {
		sid string
		req runner.SendRequest
	}
	followUps []struct {
		sid string
		req runner.SendRequest
	}
	aborts    []string
	models    []struct{ sid, model string }
	thinkings []struct{ sid, level string }
	compacts  []string
}

func (f *fakeComposerRunner) Send(ctx context.Context, sid string, req runner.SendRequest) error {
	f.mu.Lock()
	f.sends = append(f.sends, struct {
		sid string
		req runner.SendRequest
	}{sid, req})
	fn := f.sendFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid, req)
	}
	return nil
}

func (f *fakeComposerRunner) Steer(ctx context.Context, sid string, req runner.SendRequest) error {
	f.mu.Lock()
	f.steers = append(f.steers, struct {
		sid string
		req runner.SendRequest
	}{sid, req})
	fn := f.steerFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid, req)
	}
	return nil
}

func (f *fakeComposerRunner) FollowUp(ctx context.Context, sid string, req runner.SendRequest) error {
	f.mu.Lock()
	f.followUps = append(f.followUps, struct {
		sid string
		req runner.SendRequest
	}{sid, req})
	fn := f.followUpFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid, req)
	}
	return nil
}

func (f *fakeComposerRunner) Abort(sid string) error {
	f.mu.Lock()
	f.aborts = append(f.aborts, sid)
	fn := f.abortFn
	f.mu.Unlock()
	if fn != nil {
		return fn(sid)
	}
	return nil
}

func (f *fakeComposerRunner) SetModel(ctx context.Context, sid, model string, opts ...agent.SetModelOption) error {
	f.mu.Lock()
	f.models = append(f.models, struct{ sid, model string }{sid, model})
	fn := f.setModelFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid, model, opts...)
	}
	return nil
}

func (f *fakeComposerRunner) SetThinkingLevel(ctx context.Context, sid, level string) error {
	f.mu.Lock()
	f.thinkings = append(f.thinkings, struct{ sid, level string }{sid, level})
	fn := f.setThinkingFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid, level)
	}
	return nil
}

func (f *fakeComposerRunner) Compact(ctx context.Context, sid, instructions string) (*agent.CompactionResult, error) {
	f.mu.Lock()
	f.compacts = append(f.compacts, sid)
	fn := f.compactFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sid, instructions)
	}
	return &agent.CompactionResult{TokensBefore: 120000, TokensAfter: 38000}, nil
}

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 30, G: 150, B: 220, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestComposerStateDraftIsolationAndReload(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	catalog := config.NewCatalog([]config.ModelEntry{
		{ID: "claude-sonnet-4", Label: "Sonnet 4", Provider: "anthropic", ThinkingLevel: "medium"},
		{ID: "claude-opus-4", Label: "Opus 4", Provider: "anthropic", ThinkingLevel: "high"},
	})
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, catalog)

	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	cs.OnSessionSwitching("", "s1")
	cs.Draft.Set("draft for s1")
	cs.AddImageBytes("a.png", "image/png", testPNGBytes(t))
	waitFor(t, tt, time.Second, func() bool {
		return len(cs.Attachments.Peek()) == 1
	}, "attachment decoded for s1")

	// Same-ID reload must NOT clear draft or attachments.
	cs.OnSessionSwitching("s1", "s1")
	if cs.Draft.Peek() != "draft for s1" || len(cs.Attachments.Peek()) != 1 {
		t.Fatal("same-ID reload unexpectedly cleared draft/attachments")
	}

	// Switch to s2 -> clean draft.
	cs.OnSessionSwitching("s1", "s2")
	if cs.Draft.Peek() != "" || len(cs.Attachments.Peek()) != 0 {
		t.Fatalf("expected clean draft on s2, got %q / %d", cs.Draft.Peek(), len(cs.Attachments.Peek()))
	}
	cs.Draft.Set("draft for s2")

	// Switch back to s1 -> preserved draft + attachment.
	cs.OnSessionSwitching("s2", "s1")
	if cs.Draft.Peek() != "draft for s1" || len(cs.Attachments.Peek()) != 1 {
		t.Fatalf("expected s1 draft/attachment restored, got %q / %d", cs.Draft.Peek(), len(cs.Attachments.Peek()))
	}

	// Deleting s1 clears its state.
	cs.OnSessionDeleted("s1")
	if cs.Draft.Peek() != "" || len(cs.Attachments.Peek()) != 0 {
		t.Fatal("expected active deleted session state cleared")
	}
}

func TestComposerStateSendSwitchIsolationAndFailurePreservation(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	blockCh := make(chan struct{})
	startedCh := make(chan struct{}, 1)
	cr.sendFn = func(_ context.Context, _ string, _ runner.SendRequest) error {
		startedCh <- struct{}{}
		<-blockCh
		return nil
	}

	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s1",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})
	cs.OnSessionSwitching("", "s1")
	cs.Draft.Set("hello s1")
	cs.SubmitSend()

	<-startedCh
	// Switch to s2 while s1 Send is in flight and type into s2.
	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s2",
		Status:    runner.SessionStatus{SessionID: "s2", State: runner.StateIdle},
	})
	cs.OnSessionSwitching("s1", "s2")
	cs.Draft.Set("keep me in s2")
	if cs.Submitting.Peek() {
		t.Fatal("s2 should not inherit s1's Submitting state")
	}

	close(blockCh)
	waitFor(t, tt, time.Second, func() bool {
		return !cs.submittingBySession["s1"]
	}, "s1 send completed")

	if cs.Draft.Peek() != "keep me in s2" {
		t.Fatalf("s1 send completion clobbered s2 draft: %q", cs.Draft.Peek())
	}

	// Failure preserves draft and surfaces conflict message.
	cr.mu.Lock()
	cr.sendFn = func(_ context.Context, _ string, _ runner.SendRequest) error {
		return runner.ErrExternalConflict
	}
	cr.mu.Unlock()

	cs.SubmitSend()
	waitFor(t, tt, time.Second, func() bool {
		return cs.ErrorMsg.Peek() != "" && !cs.Submitting.Peek()
	}, "conflict error surfaced")
	if cs.Draft.Peek() != "keep me in s2" {
		t.Fatalf("expected draft preserved on Send error, got %q", cs.Draft.Peek())
	}
}

func TestComposerStateImagesValidationAndLimits(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, nil)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	dir := t.TempDir()
	txtPath := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(txtPath, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs.AddFiles([]string{txtPath})
	if cs.ErrorMsg.Peek() == "" {
		t.Fatal("expected unsupported extension error")
	}

	// .webp is intentionally rejected consistently with stdlib image.Decode support.
	webpPath := filepath.Join(dir, "pic.webp")
	if err := os.WriteFile(webpPath, []byte("RIFF\x00\x00\x00\x00WEBP"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs.ErrorMsg.Set("")
	cs.AddFiles([]string{webpPath})
	if cs.ErrorMsg.Peek() == "" {
		t.Fatal("expected .webp consistently rejected")
	}

	badPNG := filepath.Join(dir, "bad.png")
	if err := os.WriteFile(badPNG, []byte("not a png"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs.AddFiles([]string{badPNG})
	waitFor(t, tt, time.Second, func() bool {
		return cs.ErrorMsg.Peek() != ""
	}, "decode error surfaced")

	// Valid PNG file accepted and removable.
	validPath := filepath.Join(dir, "ok.png")
	if err := os.WriteFile(validPath, testPNGBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	cs.AddFiles([]string{validPath})
	waitFor(t, tt, time.Second, func() bool {
		return len(cs.Attachments.Peek()) == 1
	}, "valid image added")

	attID := cs.Attachments.Peek()[0].ID
	cs.RemoveAttachment(attID)
	if len(cs.Attachments.Peek()) != 0 {
		t.Fatal("expected attachment removed")
	}

	// Enforce MaxImageBytes.
	oversized := make([]byte, MaxImageBytes+1)
	cs.AddImageBytes("huge.png", "image/png", oversized)
	if cs.ErrorMsg.Peek() == "" {
		t.Fatal("expected oversized image rejected")
	}

	// Enforce MaxImageAttachments.
	pngBytes := testPNGBytes(t)
	for range MaxImageAttachments {
		cs.AddImageBytes("x.png", "image/png", pngBytes)
	}
	waitFor(t, tt, 2*time.Second, func() bool {
		return len(cs.Attachments.Peek()) == MaxImageAttachments
	}, "max attachments added")
	cs.AddImageBytes("extra.png", "image/png", pngBytes)
	if cs.ErrorMsg.Peek() == "" {
		t.Fatal("expected extra attachment rejected")
	}
}

func TestComposerStateModelThinkingRollbackAndCompactAndAbort(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{
		setModelFn: func(_ context.Context, _, _ string, _ ...agent.SetModelOption) error {
			return errors.New("model rejected")
		},
		setThinkingFn: func(_ context.Context, _, _ string) error {
			return errors.New("thinking rejected")
		},
	}
	catalog := config.NewCatalog([]config.ModelEntry{
		{ID: "m1", Label: "Model One", Provider: "p1"},
		{ID: "m1", Label: "Model One", Provider: "p2"},
	})
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, catalog)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	// Disambiguated duplicate labels.
	labels := cs.ModelOptionLabels.Get()
	if !slices.Contains(labels, "Model One (p1)") || !slices.Contains(labels, "Model One (p2)") {
		t.Fatalf("expected provider-disambiguated labels, got %v", labels)
	}

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID:     "s1",
		Model:         "m1",
		Provider:      "p1",
		ThinkingLevel: "low",
		Status:        runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})
	cs.SyncSessionModel("m1", "p1", "low")
	if cs.SelectedModel.Peek() != "Model One (p1)" || cs.SelectedThinking.Peek() != "low" {
		t.Fatalf("unexpected synced model/thinking: %q / %q", cs.SelectedModel.Peek(), cs.SelectedThinking.Peek())
	}

	// Custom model not in catalog still appears in ModelOptionLabels.
	cs.SyncSessionModel("custom-model-xyz", "", "")
	if !slices.Contains(cs.ModelOptionLabels.Get(), "custom-model-xyz") {
		t.Fatalf("expected custom model appended to options, got %v", cs.ModelOptionLabels.Get())
	}

	// Sync back to m1/p1, try changing and verify rollback on error.
	cs.SyncSessionModel("m1", "p1", "low")
	cs.SelectedModel.Set("Model One (p2)")
	cs.ApplySelectedModel()
	waitFor(t, tt, time.Second, func() bool {
		return cs.SelectedModel.Peek() == "Model One (p1)"
	}, "model rolled back on error")

	cs.SelectedThinking.Set("high")
	cs.ApplySelectedThinking()
	waitFor(t, tt, time.Second, func() bool {
		return cs.SelectedThinking.Peek() == "low"
	}, "thinking rolled back on error")

	// Compact runs on idle session.
	cs.TriggerCompact()
	waitFor(t, tt, time.Second, func() bool {
		cr.mu.Lock()
		defer cr.mu.Unlock()
		return len(cr.compacts) == 1
	}, "compact called")

	// Abort runs only when running / awaiting approval.
	cs.AbortCurrent()
	time.Sleep(15 * time.Millisecond)
	cr.mu.Lock()
	abortIdle := len(cr.aborts)
	cr.mu.Unlock()
	if abortIdle != 0 {
		t.Fatalf("Abort should not run when idle, got %d calls", abortIdle)
	}

	chat.Status.Set(runner.SessionStatus{SessionID: "s1", State: runner.StateAwaitingApproval})
	cs.AbortCurrent()
	waitFor(t, tt, time.Second, func() bool {
		cr.mu.Lock()
		defer cr.mu.Unlock()
		return len(cr.aborts) == 1 && cr.aborts[0] == "s1"
	}, "abort called while awaiting approval")
}

// Regression tests for PR #5 review findings.
func TestComposerStateSendPreservesNewEditsAndAttachmentsInFlight(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	blockCh := make(chan struct{})
	startedCh := make(chan struct{}, 1)
	cr.sendFn = func(_ context.Context, _ string, _ runner.SendRequest) error {
		startedCh <- struct{}{}
		<-blockCh
		return nil
	}

	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s1",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})
	cs.OnSessionSwitching("", "s1")
	cs.Draft.Set("original text")
	cs.AddImageBytes("old.png", "image/png", testPNGBytes(t))
	waitFor(t, tt, time.Second, func() bool { return len(cs.Attachments.Peek()) == 1 }, "old attachment ready")

	cs.SubmitSend()
	<-startedCh

	// User edits draft and attaches a new image while Send is still in flight.
	cs.Draft.Set("new draft typed mid-send")
	cs.AddImageBytes("new.png", "image/png", testPNGBytes(t))
	waitFor(t, tt, time.Second, func() bool { return len(cs.Attachments.Peek()) == 2 }, "new attachment ready")

	// Switch away to s2 before releasing s1's Send.
	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s2",
		Status:    runner.SessionStatus{SessionID: "s2", State: runner.StateIdle},
	})
	cs.OnSessionSwitching("s1", "s2")

	close(blockCh)
	waitFor(t, tt, time.Second, func() bool {
		return !cs.submittingBySession["s1"]
	}, "s1 send completed")

	// Switch back to s1 -> new draft and new attachment MUST survive; old attachment consumed.
	cs.OnSessionSwitching("s2", "s1")
	if cs.Draft.Peek() != "new draft typed mid-send" {
		t.Fatalf("expected new draft preserved, got %q", cs.Draft.Peek())
	}
	atts := cs.Attachments.Peek()
	if len(atts) != 1 || atts[0].Name != "new.png" {
		t.Fatalf("expected only new.png preserved, got %+v", atts)
	}
}

func TestComposerStateProviderSelectionAndConfigPendingBlocksSend(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	blockModel := make(chan struct{})
	startedModel := make(chan struct{}, 1)
	cr.setModelFn = func(_ context.Context, _, _ string, _ ...agent.SetModelOption) error {
		startedModel <- struct{}{}
		<-blockModel
		return nil
	}

	catalog := config.NewCatalog([]config.ModelEntry{
		{ID: "gpt-4o", Label: "GPT-4o", Provider: "gw-a", ThinkingLevel: "low"},
		{ID: "gpt-4o", Label: "GPT-4o", Provider: "gw-b", ThinkingLevel: "high"},
	})
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, catalog)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	// Selecting gw-b preserves provider in DefaultNewSessionSelection.
	cs.SelectedModel.Set("GPT-4o (gw-b)")
	sel, ok := cs.DefaultNewSessionSelection()
	if !ok || sel.ID != "gpt-4o" || sel.Provider != "gw-b" {
		t.Fatalf("unexpected DefaultNewSessionSelection: %+v ok=%v", sel, ok)
	}

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s1",
		Model:     "gpt-4o",
		Provider:  "gw-a",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})
	cs.OnSessionSwitching("", "s1")
	cs.Draft.Set("must wait for switch")
	cs.SelectedModel.Set("GPT-4o (gw-b)")
	cs.ApplySelectedModel()
	<-startedModel

	if !cs.ConfigPending.Peek() {
		t.Fatal("expected ConfigPending=true while SetModel is in flight")
	}
	cs.SubmitSend()
	cs.TriggerCompact()
	time.Sleep(15 * time.Millisecond)
	cr.mu.Lock()
	sendsWhilePending := len(cr.sends)
	compactsWhilePending := len(cr.compacts)
	cr.mu.Unlock()
	if sendsWhilePending != 0 || compactsWhilePending != 0 {
		t.Fatalf("Send/Compact must be blocked during SetModel, sends=%d compacts=%d", sendsWhilePending, compactsWhilePending)
	}

	close(blockModel)
	waitFor(t, tt, time.Second, func() bool {
		return !cs.ConfigPending.Peek() && chat.Provider.Peek() == "gw-b"
	}, "SetModel completed and provider synced")

	cs.SubmitSend()
	waitFor(t, tt, time.Second, func() bool {
		cr.mu.Lock()
		defer cr.mu.Unlock()
		return len(cr.sends) == 1
	}, "Send allowed after SetModel completed")
}

func TestComposerStateHugeImageDimensionRejectedAndSlotReservation(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, nil)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	// Create a highly compressed PNG exceeding MaxImageDimension (8192).
	huge := image.NewPaletted(image.Rect(0, 0, MaxImageDimension+100, 1), color.Palette{color.Black})
	var buf bytes.Buffer
	if err := png.Encode(&buf, huge); err != nil {
		t.Fatal(err)
	}
	cs.AddImageBytes("bomb.png", "image/png", buf.Bytes())
	waitFor(t, tt, time.Second, func() bool {
		return cs.ErrorMsg.Peek() != "" && cs.reservedSlotsBySession[""] == 0
	}, "huge dimension PNG rejected and slot released")
	if len(cs.Attachments.Peek()) != 0 {
		t.Fatal("huge dimension PNG must not be attached")
	}

	// Slot reservation blocks burst exceeding MaxImageAttachments before decode finishes.
	cs.ErrorMsg.Set("")
	pngBytes := testPNGBytes(t)
	for range MaxImageAttachments + 3 {
		cs.AddImageBytes("burst.png", "image/png", pngBytes)
	}
	if cs.ErrorMsg.Peek() == "" {
		t.Fatal("expected burst overflow rejected immediately via slot reservation")
	}
	waitFor(t, tt, 2*time.Second, func() bool {
		return cs.reservedSlotsBySession[""] == 0
	}, "all reserved slots released")
	if got := len(cs.Attachments.Peek()); got != MaxImageAttachments {
		t.Fatalf("expected exactly %d attachments, got %d", MaxImageAttachments, got)
	}
}

func TestComposerStateUsesConfiguredModelsAndDefaults(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	chat := NewChatState(fr, ChatStateOptions{})

	userModels := []config.ModelEntry{
		{ID: "MiniMax-M4", Provider: "minimax-cn"},
		{ID: "k3.2-flash", Label: "K3.2 Flash", Provider: "kimi-coding", ContextWindow: config.StringVal("500K")},
	}
	appCfg := config.Config{
		Model:         "k3.2-flash",
		ThinkingLevel: "high",
		Models:        userModels,
	}
	catalog := config.NewCatalog(userModels)
	if fullLen := len(catalog.List(config.ModelFilter{})); fullLen <= len(userModels) {
		t.Fatalf("expected catalog to include built-in presets (>%d), got %d", len(userModels), fullLen)
	}

	cs := NewComposerStateWithConfig(cr, chat, appCfg, catalog)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	// Only configured [[models]] should appear (no built-in presets without API keys).
	avail := cs.AvailableModels.Peek()
	if len(avail) != 2 {
		t.Fatalf("expected only 2 configured models, got %d: %+v", len(avail), avail)
	}
	if cs.SelectedModel.Peek() != "K3.2 Flash" {
		t.Fatalf("expected default SelectedModel = %q, got %q", "K3.2 Flash", cs.SelectedModel.Peek())
	}
	if cs.SelectedThinking.Peek() != "high" {
		t.Fatalf("expected default SelectedThinking = %q, got %q", "high", cs.SelectedThinking.Peek())
	}
	sel, ok := cs.DefaultNewSessionSelection()
	if !ok || sel.ID != "k3.2-flash" || sel.Provider != "kimi-coding" || sel.ThinkingLevel != "high" {
		t.Fatalf("unexpected DefaultNewSessionSelection: %+v ok=%v", sel, ok)
	}

	// Empty appCfg.Models falls back to full catalog.
	fallback := NewComposerStateWithConfig(cr, chat, config.Config{}, catalog)
	if got := len(fallback.AvailableModels.Peek()); got <= len(userModels) {
		t.Fatalf("expected fallback to full catalog (>%d), got %d", len(userModels), got)
	}
}

func TestComposerPreservesColdLaunchDraftAcrossSessionSwitch(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(cr, chat, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	// Enter draft and attachment on cold launch (currentSessionID == "").
	cs.Draft.Set("cold launch prompt")
	cs.AddImageBytes("draft.png", "image/png", testPNGBytes(t))
	waitFor(t, tt, time.Second, func() bool { return len(cs.Attachments.Peek()) == 1 }, "cold launch attachment ready")

	// Switch to an existing session s1.
	cs.OnSessionSwitching("", "s1")
	if cs.Draft.Peek() != "" || len(cs.Attachments.Peek()) != 0 {
		t.Fatalf("expected empty draft/attachments for s1, got draft=%q atts=%d", cs.Draft.Peek(), len(cs.Attachments.Peek()))
	}

	// Switch back to cold-launch draft mode ("") -> draft & attachment must be preserved.
	cs.OnSessionSwitching("s1", "")
	if cs.Draft.Peek() != "cold launch prompt" {
		t.Fatalf("expected cold launch draft preserved, got %q", cs.Draft.Peek())
	}
	atts := cs.Attachments.Peek()
	if len(atts) != 1 || atts[0].Name != "draft.png" {
		t.Fatalf("expected cold launch attachment draft.png preserved, got %+v", atts)
	}
}

func TestComposerApplySelectedModelInheritsProtocolWithoutExplicitBaseURL(t *testing.T) {
	fr := newFakeChatRunner()
	cr := &fakeComposerRunner{}
	var gotModel string
	var gotOptCount int
	doneCh := make(chan struct{}, 1)
	cr.setModelFn = func(_ context.Context, _, model string, opts ...agent.SetModelOption) error {
		gotModel = model
		gotOptCount = len(opts)
		doneCh <- struct{}{}
		return nil
	}

	appCfg := config.Config{
		Protocol: "openai/resp_api",
		Model:    "my-gateway-model",
		Models: []config.ModelEntry{
			{ID: "my-gateway-model", BaseURL: "https://gateway.example/v1"},
		},
	}
	catalog := config.NewCatalog(appCfg.Models)
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerStateWithConfig(cr, chat, appCfg, catalog)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s1",
		Model:     "other-model",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})
	cs.OnSessionSwitching("", "s1")
	cs.SelectedModel.Set("my-gateway-model")
	cs.ApplySelectedModel()

	select {
	case <-doneCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for SetModel")
	}
	if gotModel != "my-gateway-model" {
		t.Fatalf("got model %q, want my-gateway-model", gotModel)
	}
	if gotOptCount != 0 {
		t.Fatalf("expected 0 explicit SetModelOption (no WithModelBaseURL/WithModelProvider override), got %d", gotOptCount)
	}
}

func TestComposerDraftDirEpochRejectsABALatePicker(t *testing.T) {
	fr := newFakeChatRunner()
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(&fakeComposerRunner{}, chat, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	cs.SetDraftCwd("/work/initial")
	epochA := cs.CaptureDraftEpoch()
	if !cs.IsDraftEpoch(epochA) {
		t.Fatal("expected initial draft epoch active")
	}

	// Switch A -> B -> A.
	cs.OnSessionSwitching("", "sess-B")
	if cs.IsDraftEpoch(epochA) {
		t.Fatal("epochA must be invalid while on sess-B")
	}
	cs.OnSessionSwitching("sess-B", "")
	if cs.IsDraftEpoch(epochA) {
		t.Fatal("epochA must stay invalid after returning to a new cold draft (A -> B -> A)")
	}
	if cs.SetDraftCwdIfEpoch(epochA, "/work/stale") {
		t.Fatal("stale directory picker must not overwrite DraftCwd after A -> B -> A")
	}
	if cs.DraftCwd.Peek() != "/work/initial" {
		t.Fatalf("expected DraftCwd preserved as /work/initial, got %q", cs.DraftCwd.Peek())
	}
}

func TestComposerColdDraftMigrationPickerQuotaConservation(t *testing.T) {
	dir := t.TempDir()
	pngPath1 := filepath.Join(dir, "one.png")
	pngPath2 := filepath.Join(dir, "two.png")
	imgData := testPNGBytes(t)
	if err := os.WriteFile(pngPath1, imgData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pngPath2, imgData, 0o600); err != nil {
		t.Fatal(err)
	}

	fr := newFakeChatRunner()
	chat := NewChatState(fr, ChatStateOptions{})
	cs := NewComposerState(&fakeComposerRunner{}, chat, config.NewCatalog(nil))
	decodeBlock := make(chan struct{})
	decodeEntered := make(chan struct{}, 4)
	cs.decodeThumbFn = func(raw []byte, maxSide int) (ui.ImageSource, error) {
		decodeEntered <- struct{}{}
		<-decodeBlock
		return ui.DecodeBitmapScaled(raw, maxSide)
	}

	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
	}, 600, 400)
	defer tt.Close()

	// Capture picker target on cold draft (sessionID == "", coldEpoch == 0).
	coldTarget := cs.CaptureTarget()
	// Cold draft migrates to real session S before picker returns.
	cs.migrateColdDraftTo("sess-S")
	cs.OnSessionSwitching("", "sess-S")

	// Start a real in-flight decode on S (reserves 1 slot on sess-S).
	cs.AddImageBytes("s-own.png", "image/png", imgData)
	<-decodeEntered
	if got := cs.reservedSlotsBySession["sess-S"]; got != 1 {
		t.Fatalf("expected 1 reserved slot on sess-S, got %d", got)
	}

	// Now blocked cold-draft picker returns 2 PNGs targeting migrated coldTarget.
	cs.AddFilesToTarget(coldTarget, []string{pngPath1, pngPath2})
	if got := cs.reservedSlotsBySession[""]; got != 0 {
		t.Fatalf("expected 0 reserved slots on empty cold slot after migration, got %d", got)
	}
	if got := cs.reservedSlotsBySession["sess-S"]; got != 3 {
		t.Fatalf("expected 3 reserved slots on sess-S (1 own + 2 migrated), got %d", got)
	}
	// Wait for the first migrated file to enter decode (validPaths decode sequentially in one goroutine).
	<-decodeEntered

	// Release all decodes and wait for UI post queue to drain.
	close(decodeBlock)
	waitFor(t, tt, time.Second, func() bool {
		return cs.reservedSlotsBySession["sess-S"] == 0 && cs.reservedSlotsBySession[""] == 0
	}, "all reserved slots balanced back to zero")

	// Switch back to a fresh cold draft: full quota must be available.
	cs.OnSessionSwitching("sess-S", "")
	if len(cs.Attachments.Peek()) != 0 {
		t.Fatalf("expected fresh cold draft empty, got %d", len(cs.Attachments.Peek()))
	}
	if cs.reservedSlotsBySession[""] != 0 {
		t.Fatalf("expected empty cold slot quota unpolluted, got %d", cs.reservedSlotsBySession[""])
	}
}

func TestCommandPinTracksDraftAndBranchEdit(t *testing.T) {
	cr := &fakeComposerRunner{}
	chat := NewChatState(newFakeChatRunner(), ChatStateOptions{})
	cs := NewComposerState(cr, chat, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() { cs.Dispose(); chat.Dispose() })
	}, 600, 400)
	defer tt.Close()
	chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: "s1", Status: runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}})
	cs.OnSessionSwitching("", "s1")
	selectFoo := func() {
		cs.Draft.Set("/foo ")
		cs.PinCommand(compose.Candidate{Value: "foo", CommandPath: "project"})
		tt.Frame()
	}
	check := func(want string) {
		t.Helper()
		tt.Frame()
		req, _ := cs.request(cs.Draft.Peek(), nil)
		if req.CommandPath != want {
			t.Fatalf("draft %q pin %q, want %q", req.Text, req.CommandPath, want)
		}
	}
	selectFoo()
	cs.Draft.Set("/foo args")
	check("project")
	cs.EnterBranchEdit("/foo history")
	check("")
	cs.PinCommand(compose.Candidate{Value: "foo", CommandPath: "other"})
	cs.ExitBranchEdit(true)
	check("project")
	cs.SubmitSend()
	waitFor(t, tt, time.Second, func() bool { return !cs.Submitting.Peek() && cs.Draft.Peek() == "" }, "consumed selected command")
	cs.Draft.Set("/foo new")
	check("")
	for _, s := range []string{"", "/bar "} {
		selectFoo()
		cs.Draft.Set(s)
		tt.Frame()
		cs.Draft.Set("/foo typed")
		check("")
	}
}

func TestQueueClosedDuringSubmitPreservesDraft(t *testing.T) {
	chat := NewChatState(newFakeChatRunner(), ChatStateOptions{})
	reject := func(context.Context, string, runner.SendRequest) error { return agent.ErrSessionIdle }
	cs := NewComposerState(&fakeComposerRunner{steerFn: reject, followUpFn: reject}, chat, nil)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		cs.Bind(ui.Current())
		ui.OnCleanup(func() { cs.Dispose(); chat.Dispose() })
	}, 600, 400)
	defer tt.Close()
	chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: "s1", Status: runner.SessionStatus{SessionID: "s1", State: runner.StateRunning}})
	cs.OnSessionSwitching("", "s1")
	cs.Draft.Set("for A")
	cs.Attachments.Set([]*ImageAttachment{{ID: "original"}})
	for _, send := range []func(){cs.SubmitSteer, cs.SubmitFollowUp} {
		send()
		waitFor(t, tt, time.Second, func() bool { return !cs.Submitting.Peek() && cs.ErrorMsg.Peek() != "" }, "queue rejected")
		if cs.Draft.Peek() != "for A" || len(cs.Attachments.Peek()) != 1 {
			t.Fatal("late enqueue consumed draft or attachment")
		}
	}
}

func TestTerminalDraft(t *testing.T) {
	chat := NewChatState(newFakeChatRunner(), ChatStateOptions{})
	r := &fakeComposerRunner{}
	c := NewComposerState(r, chat, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		c.Bind(ui.Current())
		ui.OnCleanup(c.Dispose)
		ui.OnCleanup(chat.Dispose)
	}, 640, 500)
	defer tt.Close()
	open := func(id string) {
		chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: id, Status: runner.SessionStatus{SessionID: id, State: runner.StateIdle}})
		c.OnSessionSwitching(c.currentSessionID, id)
	}
	open("a")
	if c.AddTerminal("b", "tab", "wrong") || !c.AddTerminal("a", "tab", "/new") || !c.HasUnsent() {
		t.Fatal("source guard")
	}
	open("b")
	if len(c.TerminalBlocks.Peek()) != 0 || !c.HasUnsent() {
		t.Fatal("cached draft")
	}
	open("a")
	c.Draft.Set("keep")
	c.Attachments.Set([]*ImageAttachment{{ID: "image"}})
	c.EnterBranchEdit("edit")
	if !c.AddTerminal("a", "tab", "@image:missing") {
		t.Fatal("edit")
	}
	req, _ := c.request(c.Draft.Peek(), nil)
	if req.Text != "edit" || len(req.Terminal) != 1 || req.Terminal[0].Text != "@image:missing" {
		t.Fatal(req)
	}
	c.ExitBranchEdit(true)
	if c.Draft.Peek() != "keep" || len(c.Attachments.Peek()) != 1 || c.TerminalBlocks.Peek()[0].Text != "/new" {
		t.Fatal("stash")
	}
	c.Draft.Set("")
	c.Attachments.Set(nil)
	for i, submit := range []func(){c.SubmitSend, c.SubmitSteer, c.SubmitFollowUp} {
		if i > 0 {
			chat.Status.Set(runner.SessionStatus{SessionID: "a", State: runner.StateRunning})
			c.AddTerminal("a", "tab", "/new")
		}
		submit()
		if !c.Submitting.Peek() || c.AddTerminal("a", "tab", "late") {
			t.Fatal("submit lock")
		}
		waitFor(t, tt, time.Second, func() bool { return !c.Submitting.Peek() }, "submit")
		if len(c.TerminalBlocks.Peek()) != 0 {
			t.Fatal("not consumed")
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sends) != 1 || len(r.steers) != 1 || len(r.followUps) != 1 {
		t.Fatal("routing")
	}
	for _, req := range []runner.SendRequest{r.sends[0].req, r.steers[0].req, r.followUps[0].req} {
		if req.Text != "" || len(req.Terminal) != 1 || req.Terminal[0].Text != "/new" {
			t.Fatal(req)
		}
	}
}

func TestComposerReminderGuard(t *testing.T) {
	s := NewComposerState(nil, nil, nil)
	defer s.Dispose()
	if s.BlocksReminder() {
		t.Fatal("empty composer blocked")
	}
	s.Attachments.Set([]*ImageAttachment{{}})
	if !s.BlocksReminder() {
		t.Error("attachment")
	}
	s.Attachments.Set(nil)
	s.reservedSlotsBySession[""] = 1
	if !s.BlocksReminder() {
		t.Error("decoding")
	}
	delete(s.reservedSlotsBySession, "")
	s.ReminderOverlayOpen = func() bool { return true }
	if !s.BlocksReminder() {
		t.Error("completion menu")
	}
	s.ReminderOverlayOpen = nil
	s.RegisterFocus(nil, func() (bool, bool) { return true, true })
	if !s.BlocksReminder() {
		t.Error("IME")
	}
}
