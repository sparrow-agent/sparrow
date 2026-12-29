package state

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

type fakeChatRunner struct {
	mu                  sync.Mutex
	openFn              func(ctx context.Context, sessionID string, opts runner.OpenOptions) (*runner.SessionSnapshot, error)
	snapshotFn          func(sessionID string) (*runner.SessionSnapshot, error)
	subscribeSnapshotFn func(sessionID string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error)
	reloadFn            func(ctx context.Context, sessionID string) (*runner.SessionSnapshot, error)
	switchBranchFn      func(ctx context.Context, sessionID, targetLeafID string, withSummary bool) (*runner.SessionSnapshot, error)
	editFromFn          func(ctx context.Context, sessionID, userEntryID string, req runner.SendRequest, withSummary bool) error
	forkFn              func(ctx context.Context, sessionID, fromEntryID string, opts session.ForkOptions) (*session.Summary, error)
	exportFn            func(ctx context.Context, sessionID, outPath string, opts session.ExportOptions) error
	resolveFn           func(sessionID, approvalID string, dec agent.ApprovalDecision) error
	pinFn               func(sessionID string)
	pinnedID            string
	snaps               map[string]*runner.SessionSnapshot
	subs                map[string][]func(runner.SessionEvent)
	unsubCount          atomic.Int64
	activeSubs          atomic.Int64
	reloadCalls         atomic.Int64
	resolveCalls        []resolveCall
}

type resolveCall struct {
	sessionID  string
	approvalID string
	dec        agent.ApprovalDecision
}

func newFakeChatRunner() *fakeChatRunner {
	return &fakeChatRunner{
		snaps: make(map[string]*runner.SessionSnapshot),
		subs:  make(map[string][]func(runner.SessionEvent)),
	}
}

func bindFake(cs *ChatState, fr *fakeChatRunner, snap *runner.SessionSnapshot) {
	fr.mu.Lock()
	fr.snaps[snap.SessionID] = snap
	fr.mu.Unlock()
	cs.BindExisting(snap)
}

func (f *fakeChatRunner) OpenSession(ctx context.Context, sessionID string, opts runner.OpenOptions) (*runner.SessionSnapshot, error) {
	if f.openFn != nil {
		snap, err := f.openFn(ctx, sessionID, opts)
		if err == nil && snap != nil {
			f.mu.Lock()
			f.snaps[sessionID] = snap
			f.mu.Unlock()
		}
		return snap, err
	}
	return &runner.SessionSnapshot{
		SessionID: sessionID,
		Title:     "Test Session",
		Status:    runner.SessionStatus{SessionID: sessionID, State: runner.StateIdle},
	}, nil
}

func (f *fakeChatRunner) SwitchBranch(ctx context.Context, sessionID, targetLeafID string, withSummary bool) (*runner.SessionSnapshot, error) {
	if f.switchBranchFn != nil {
		return f.switchBranchFn(ctx, sessionID, targetLeafID, withSummary)
	}
	return &runner.SessionSnapshot{
		SessionID: sessionID,
		LeafID:    targetLeafID,
		Status:    runner.SessionStatus{SessionID: sessionID, State: runner.StateIdle},
	}, nil
}

func (f *fakeChatRunner) EditFromEntry(ctx context.Context, sessionID, userEntryID string, req runner.SendRequest, withSummary bool) error {
	if f.editFromFn != nil {
		return f.editFromFn(ctx, sessionID, userEntryID, req, withSummary)
	}
	return nil
}

func (f *fakeChatRunner) ForkSession(ctx context.Context, sessionID, fromEntryID string, opts session.ForkOptions) (*session.Summary, error) {
	if f.forkFn != nil {
		return f.forkFn(ctx, sessionID, fromEntryID, opts)
	}
	return &session.Summary{ID: "forked-" + sessionID, Cwd: opts.Cwd, Title: opts.Title}, nil
}

func (f *fakeChatRunner) ExportSessionToFile(ctx context.Context, sessionID, outPath string, opts session.ExportOptions) error {
	if f.exportFn != nil {
		return f.exportFn(ctx, sessionID, outPath, opts)
	}
	return nil
}

func (f *fakeChatRunner) Snapshot(sessionID string) (*runner.SessionSnapshot, error) {
	if f.snapshotFn != nil {
		return f.snapshotFn(sessionID)
	}
	return nil, runner.ErrSessionNotOpen
}

func (f *fakeChatRunner) ReloadSession(ctx context.Context, sessionID string) (*runner.SessionSnapshot, error) {
	f.reloadCalls.Add(1)
	if f.reloadFn != nil {
		return f.reloadFn(ctx, sessionID)
	}
	return &runner.SessionSnapshot{
		SessionID: sessionID,
		Title:     "Reloaded",
		Status:    runner.SessionStatus{SessionID: sessionID, State: runner.StateIdle},
	}, nil
}

func (f *fakeChatRunner) ResolveApproval(sessionID, approvalID string, dec agent.ApprovalDecision) error {
	f.mu.Lock()
	f.resolveCalls = append(f.resolveCalls, resolveCall{sessionID: sessionID, approvalID: approvalID, dec: dec})
	fn := f.resolveFn
	f.mu.Unlock()
	if fn != nil {
		return fn(sessionID, approvalID, dec)
	}
	return nil
}

func (f *fakeChatRunner) Subscribe(sessionID string, fn func(runner.SessionEvent)) func() {
	f.mu.Lock()
	idx := len(f.subs[sessionID])
	f.subs[sessionID] = append(f.subs[sessionID], fn)
	f.mu.Unlock()
	f.activeSubs.Add(1)

	var once sync.Once
	return func() {
		once.Do(func() {
			f.unsubCount.Add(1)
			f.activeSubs.Add(-1)
			f.mu.Lock()
			if idx < len(f.subs[sessionID]) {
				f.subs[sessionID][idx] = nil
			}
			f.mu.Unlock()
		})
	}
}

func (f *fakeChatRunner) SubscribeSnapshot(sessionID string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	if f.subscribeSnapshotFn != nil {
		return f.subscribeSnapshotFn(sessionID, fn)
	}
	unsub := f.Subscribe(sessionID, fn)
	if f.snapshotFn != nil {
		snap, err := f.snapshotFn(sessionID)
		if err != nil {
			unsub()
			return nil, nil, err
		}
		return snap, unsub, nil
	}
	f.mu.Lock()
	snap := f.snaps[sessionID]
	f.mu.Unlock()
	if snap != nil {
		return snap, unsub, nil
	}
	return &runner.SessionSnapshot{
		SessionID: sessionID,
		Title:     "Title-" + sessionID,
		Status:    runner.SessionStatus{SessionID: sessionID, State: runner.StateIdle},
	}, unsub, nil
}

func (f *fakeChatRunner) UnpinOwner(string) { f.PinSession("", "") }
func (f *fakeChatRunner) PinSession(_ string, sessionID string) {
	f.mu.Lock()
	f.pinnedID = sessionID
	fn := f.pinFn
	f.mu.Unlock()
	if fn != nil {
		fn(sessionID)
	}
}

func (f *fakeChatRunner) emit(sessionID string, ev runner.SessionEvent) {
	f.mu.Lock()
	fns := slices.Clone(f.subs[sessionID])
	f.mu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn(ev)
		}
	}
}

func waitFor(t *testing.T, tt *ui.Tester, timeout time.Duration, cond func() bool, msg string) {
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
		t.Fatalf("timed out waiting for: %s", msg)
	}
}

func makeTinyPNGBase64(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestFormatHelpers(t *testing.T) {
	t.Run("FormatJSONArgs", func(t *testing.T) {
		if got := FormatJSONArgs(nil); got != "" {
			t.Fatalf("nil args: got %q", got)
		}
		if got := FormatJSONArgs(json.RawMessage("   ")); got != "" {
			t.Fatalf("blank args: got %q", got)
		}
		if got := FormatJSONArgs(json.RawMessage(`{"a":1}`)); !strings.Contains(got, "\n  \"a\": 1\n") {
			t.Fatalf("pretty args mismatch: %q", got)
		}
		if got := FormatJSONArgs(json.RawMessage(" {bad json ")); got != "{bad json" {
			t.Fatalf("invalid json fallback mismatch: %q", got)
		}
	})

	t.Run("ExtractToolSummary", func(t *testing.T) {
		longCmd := "echo " + strings.Repeat("中", 100) + "\nsecond line"
		gotBash := ExtractToolSummary("bash", json.RawMessage(`{"command":`+mustQuote(t, longCmd)+`}`))
		if strings.Contains(gotBash, "second line") || !strings.HasSuffix(gotBash, "…") {
			t.Fatalf("bash multiline/truncation mismatch: %q", gotBash)
		}
		if n := utf8.RuneCountInString(gotBash); n != 81 {
			t.Fatalf("expected 80 runes + ellipsis (81), got %d (%q)", n, gotBash)
		}
		if got := ExtractToolSummary("read", json.RawMessage(`{"path":"app/main.go"}`)); got != "app/main.go" {
			t.Fatalf("read path: got %q", got)
		}
		if got := ExtractToolSummary("write", json.RawMessage(`{"file_path":"a/b.go"}`)); got != "a/b.go" {
			t.Fatalf("write file_path: got %q", got)
		}
		if got := ExtractToolSummary("edit", json.RawMessage(`{"path":"x.go"}`)); got != "x.go" {
			t.Fatalf("edit path: got %q", got)
		}
		if got := ExtractToolSummary("grep", json.RawMessage(`{"pattern":"TODO"}`)); got != "TODO" {
			t.Fatalf("grep pattern: got %q", got)
		}
		if got := ExtractToolSummary("find", json.RawMessage(`{"query":"*.go"}`)); got != "*.go" {
			t.Fatalf("find query: got %q", got)
		}
		if got := ExtractToolSummary("custom", json.RawMessage(`{ "k": "v", "n": 2 }`)); got != `{"k":"v","n":2}` {
			t.Fatalf("custom compact: got %q", got)
		}
	})

	t.Run("TruncateOutput", func(t *testing.T) {
		p, trunc, _ := TruncateOutput("short", 10)
		if trunc || p != "short" {
			t.Fatalf("expected no truncation, got %q trunc=%v", p, trunc)
		}
		cjk := strings.Repeat("汉", 4000) // 12000 bytes, 3 bytes/rune
		p, trunc, kib := TruncateOutput(cjk, ToolOutputTruncateBytes)
		if !trunc {
			t.Fatal("expected truncation")
		}
		if !utf8.ValidString(p) {
			t.Fatal("truncated output split a UTF-8 rune")
		}
		if len(p) > ToolOutputTruncateBytes {
			t.Fatalf("truncated output %d exceeds cap %d", len(p), ToolOutputTruncateBytes)
		}
		if kib < 11.7 || kib > 11.8 {
			t.Fatalf("unexpected totalKiB: %.2f", kib)
		}
	})

	t.Run("Durations", func(t *testing.T) {
		if got := FormatDuration(0); got != "" {
			t.Fatalf("0 duration: %q", got)
		}
		if got := FormatDuration(42 * time.Millisecond); got != "42ms" {
			t.Fatalf("ms duration: %q", got)
		}
		if got := FormatDuration(2500 * time.Millisecond); got != "2.5s" {
			t.Fatalf("s duration: %q", got)
		}
		if got := FormatDuration(65 * time.Second); got != "1m5s" {
			t.Fatalf("m duration: %q", got)
		}
		if got := FormatThinkingDuration(900 * time.Millisecond); got != "" {
			t.Fatalf("sub-1s thinking duration should be empty, got %q", got)
		}
		if got := FormatThinkingDuration(3400 * time.Millisecond); got != "3s" {
			t.Fatalf("thinking duration: %q", got)
		}
	})

	t.Run("ShortenPath", func(t *testing.T) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			t.Skip("no home dir")
		}
		if got := ShortenPath(home); got != "~" {
			t.Fatalf("home dir: got %q", got)
		}
		if got := ShortenPath(filepath.Join(home, "proj", "sparrow")); got != "~/proj/sparrow" {
			t.Fatalf("sub path: got %q", got)
		}
		if got := ShortenPath("/tmp/other"); got != "/tmp/other" {
			t.Fatalf("outside home: got %q", got)
		}
	})
}

func mustQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type manualTimer struct {
	stopped atomic.Bool
}

func (m *manualTimer) Stop() bool {
	return m.stopped.CompareAndSwap(false, true)
}

func TestChatStateCoalescingAndImmediateEvents(t *testing.T) {
	fr := newFakeChatRunner()
	cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 40 * time.Millisecond})

	var timerMu sync.Mutex
	var timerCalls int
	var pendingTimer *manualTimer
	var pendingFn func()
	cs.afterFunc = func(_ time.Duration, fn func()) flushTimer {
		mt := &manualTimer{}
		timerMu.Lock()
		timerCalls++
		pendingTimer = mt
		pendingFn = fn
		timerMu.Unlock()
		return mt
	}

	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(func() string { return fmt.Sprintf("%d", len(cs.Items.Get())) })
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "Coalesce",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})

	var sb strings.Builder
	for i := range 100 {
		sb.WriteByte('a')
		it := timeline.Item{
			ID:        "a1",
			Kind:      timeline.ItemAssistant,
			Assistant: &timeline.AssistantItem{Text: sb.String(), Streaming: true},
		}
		op := timeline.OpUpdate
		if i == 0 {
			op = timeline.OpAppend
		}
		fr.emit("s1", runner.SessionEvent{
			SessionID: "s1",
			Kind:      runner.SessionEventPatch,
			Patch:     &timeline.Patch{Op: op, Item: &it},
		})
	}

	// Deterministic contract check: before the scheduled flush runs, Frame must NOT apply deltas.
	tt.Frame()
	timerMu.Lock()
	gotCalls := timerCalls
	mt := pendingTimer
	fire := pendingFn
	timerMu.Unlock()
	if gotCalls != 1 || fire == nil {
		t.Fatalf("expected exactly 1 coalesced timer schedule, got %d", gotCalls)
	}
	if got := len(cs.Items.Peek()); got != 0 {
		t.Fatalf("expected deltas held until coalesced flush triggers, got %d items", got)
	}

	// Manually fire the coalesced timer.
	if !mt.stopped.Load() {
		fire()
	}
	tt.Frame()
	items := cs.Items.Peek()
	if len(items) != 1 || len(items[0].Text.Peek()) != 100 {
		t.Fatalf("expected 1 coalesced item with 100 bytes, got len=%d", len(items))
	}

	rowPtr := items[0]

	// ApprovalRequired flushes immediately without waiting for coalesce interval.
	apItem := timeline.Item{
		ID:   "approval:ap1",
		Kind: timeline.ItemApproval,
		Approval: &timeline.ApprovalItem{
			ApprovalID: "ap1",
			ToolCallID: "t1",
			ToolName:   "bash",
			Summary:    "rm -rf tmp",
			Status:     timeline.ApprovalPending,
		},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpAppend, Item: &apItem},
	})
	tt.Frame()
	if len(cs.Items.Peek()) != 2 {
		t.Fatalf("expected immediate approval flush, got %d items", len(cs.Items.Peek()))
	}
	if cs.Items.Peek()[0] != rowPtr {
		t.Fatal("existing row pointer changed on append")
	}

	// Conflict flushes immediately.
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventConflict,
		Message:   "modified externally",
	})
	tt.Frame()
	if got := cs.ConflictMsg.Peek(); got != "modified externally" {
		t.Fatalf("expected immediate conflict msg, got %q", got)
	}
}

func TestChatStateOpenAndBindMissingCwdAndSessionSwitch(t *testing.T) {
	fr := newFakeChatRunner()
	var missingSeen string
	var missingCwd string

	fr.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		if sid == "missing" {
			return nil, &session.MissingCwdError{SessionID: sid, OriginalCwd: "/gone/path"}
		}
		return &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "Title-" + sid,
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
			Timeline: timeline.Snapshot{
				Items: []timeline.Item{
					{
						ID:       "th1",
						Kind:     timeline.ItemThinking,
						Thinking: &timeline.ThinkingItem{Text: "deep thought", Streaming: false},
					},
				},
			},
		}, nil
	}

	cs := NewChatState(fr, ChatStateOptions{
		CoalesceInterval: 5 * time.Millisecond,
		OnMissingCwd: func(sid string, err *session.MissingCwdError) {
			missingSeen = sid
			missingCwd = err.OriginalCwd
		},
	})

	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	// Missing cwd invokes callback without leaving subscriptions.
	cs.OpenAndBind("missing", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool { return missingSeen == "missing" }, "missing cwd callback")
	if missingCwd != "/gone/path" {
		t.Fatalf("unexpected missing cwd: %q", missingCwd)
	}
	if fr.activeSubs.Load() != 0 {
		t.Fatalf("expected 0 active subs after missing cwd, got %d", fr.activeSubs.Load())
	}

	// Open session A and expand thinking block.
	cs.OpenAndBind("sA", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool { return cs.SessionID.Peek() == "sA" && len(cs.Items.Peek()) == 1 }, "sA opened")
	cs.ToggleExpanded(cs.Items.Peek()[0])
	if !cs.Items.Peek()[0].Expanded.Peek() {
		t.Fatal("expected thinking row expanded")
	}

	// Reload keeps expanded state via expandedCache.
	fr.reloadFn = func(_ context.Context, sid string) (*runner.SessionSnapshot, error) {
		return &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "Reloaded-" + sid,
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
			Timeline: timeline.Snapshot{
				Items: []timeline.Item{
					{
						ID:       "th1",
						Kind:     timeline.ItemThinking,
						Thinking: &timeline.ThinkingItem{Text: "deep thought updated", Streaming: false},
					},
				},
			},
		}, nil
	}
	cs.ReloadCurrent()
	waitFor(t, tt, time.Second, func() bool { return cs.Title.Peek() == "Reloaded-sA" }, "sA reloaded")
	if !cs.Items.Peek()[0].Expanded.Peek() {
		t.Fatal("expected expanded state preserved across reload")
	}

	// Switch to session B; stale event emitted for sA must be dropped.
	cs.OpenAndBind("sB", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool { return cs.SessionID.Peek() == "sB" }, "sB opened")
	if fr.activeSubs.Load() != 1 {
		t.Fatalf("expected exactly 1 active sub after switch, got %d", fr.activeSubs.Load())
	}
	fr.emit("sA", runner.SessionEvent{
		SessionID: "sA",
		Kind:      runner.SessionEventConflict,
		Message:   "stale conflict",
	})
	tt.Frame()
	if cs.ConflictMsg.Peek() != "" {
		t.Fatalf("stale sA event leaked into sB: %q", cs.ConflictMsg.Peek())
	}
}

func TestChatStateAsyncImageDecodeAndFailure(t *testing.T) {
	fr := newFakeChatRunner()
	cs := NewChatState(fr, ChatStateOptions{})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	validPNG := makeTinyPNGBase64(t)
	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "img-sess",
		Title:     "Images",
		Status:    runner.SessionStatus{SessionID: "img-sess", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:   "u1",
					Kind: timeline.ItemUser,
					User: &timeline.UserItem{
						Text: "check images",
						Images: []timeline.ImageRef{
							{MIMEType: "image/png", Data: validPNG},
							{MIMEType: "image/png", Data: "!!!not-base64!!!"},
						},
					},
				},
			},
		},
	})

	waitFor(t, tt, 2*time.Second, func() bool {
		imgs := cs.Items.Peek()[0].Images.Peek()
		return len(imgs) == 2 && imgs[0].Decoded && imgs[1].Decoded
	}, "images decoded")

	imgs := cs.Items.Peek()[0].Images.Peek()
	if imgs[0].Failed || imgs[0].Source == nil {
		t.Fatalf("expected valid PNG decoded, got failed=%v source=%v", imgs[0].Failed, imgs[0].Source)
	}
	if !imgs[1].Failed || imgs[1].Source != nil {
		t.Fatalf("expected invalid image marked failed, got failed=%v source=%v", imgs[1].Failed, imgs[1].Source)
	}
}

func TestChatStateResolveApprovalResetsOnError(t *testing.T) {
	fr := newFakeChatRunner()
	var errToReturn = errors.New("boom")
	fr.resolveFn = func(_, _ string, _ agent.ApprovalDecision) error {
		return errToReturn
	}
	cs := NewChatState(fr, ChatStateOptions{})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "ap-sess",
		Status:    runner.SessionStatus{SessionID: "ap-sess", State: runner.StateAwaitingApproval},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:   "approval:a1",
					Kind: timeline.ItemApproval,
					Approval: &timeline.ApprovalItem{
						ApprovalID: "a1",
						ToolCallID: "t1",
						ToolName:   "bash",
						Status:     timeline.ApprovalPending,
					},
				},
			},
		},
	})

	row := cs.Items.Peek()[0]
	cs.ResolveApproval("a1", agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeOnce})
	if !row.Approval.Peek().Submitting {
		t.Fatal("expected Submitting=true immediately on ResolveApproval")
	}

	waitFor(t, tt, time.Second, func() bool {
		return !row.Approval.Peek().Submitting
	}, "Submitting reset after error")
}

func TestChatStateReloadNoDoubleResetAndClearsStaleBufferedState(t *testing.T) {
	fr := newFakeChatRunner()
	cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 80 * time.Millisecond})
	var syncCount atomic.Int64
	cs.opts.OnSessionSynced = func(*runner.SessionSnapshot) {
		syncCount.Add(1)
	}

	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "Initial",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Usage: timeline.UsageSnapshot{TotalInputTokens: 10},
		},
	})
	syncCount.Store(0)

	// When ReloadSession emits SessionEventReloaded (like real SessionManager),
	// ReloadCurrent must not enqueue a second duplicate reset.
	fr.reloadFn = func(_ context.Context, sid string) (*runner.SessionSnapshot, error) {
		snap := &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "ReloadedOnce",
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
			Timeline: timeline.Snapshot{
				Usage: timeline.UsageSnapshot{TotalInputTokens: 50},
				Queue: timeline.QueueState{SteerCount: 0},
			},
		}
		// Buffer stale status/usage/queue before the reload event arrives in the same batch.
		staleStatus := runner.SessionStatus{SessionID: sid, State: runner.StateRunning, Model: "stale-model"}
		fr.emit(sid, runner.SessionEvent{
			SessionID: sid,
			Kind:      runner.SessionEventStatus,
			Status:    &staleStatus,
		})
		fr.emit(sid, runner.SessionEvent{
			SessionID: sid,
			Kind:      runner.SessionEventPatch,
			Patch: &timeline.Patch{
				Op:    timeline.OpUpdate,
				Usage: timeline.UsageSnapshot{TotalInputTokens: 999},
				Queue: timeline.QueueState{SteerCount: 7},
			},
		})
		fr.emit(sid, runner.SessionEvent{
			SessionID: sid,
			Kind:      runner.SessionEventReloaded,
			Snapshot:  snap,
		})
		return snap, nil
	}

	cs.ReloadCurrent()
	waitFor(t, tt, time.Second, func() bool {
		return cs.Title.Peek() == "ReloadedOnce"
	}, "reload applied")
	time.Sleep(20 * time.Millisecond)
	tt.Frame()

	if got := syncCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 OnSessionSynced call on reload, got %d", got)
	}
	if got := cs.Model.Peek(); got == "stale-model" {
		t.Fatalf("expected stale pre-reload status discarded, got model=%q", got)
	}
	if got := cs.Usage.Peek().TotalInputTokens; got != 50 {
		t.Fatalf("expected stale pre-reload usage discarded, got %d", got)
	}
	if got := cs.Queue.Peek().SteerCount; got != 0 {
		t.Fatalf("expected stale pre-reload queue discarded, got %d", got)
	}

	// Verify fallback when ReloadSession returns snapshot without emitting SessionEventReloaded.
	fr.reloadFn = func(_ context.Context, sid string) (*runner.SessionSnapshot, error) {
		return &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "ReloadedFallback",
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
		}, nil
	}
	cs.ReloadCurrent()
	waitFor(t, tt, time.Second, func() bool {
		return cs.Title.Peek() == "ReloadedFallback"
	}, "fallback reload applied")
	if got := syncCount.Load(); got != 2 {
		t.Fatalf("expected 2 OnSessionSynced calls total, got %d", got)
	}
}

func TestChatStateCommitSessionPreservesPostSubscribeConflict(t *testing.T) {
	fr := newFakeChatRunner()
	subEntered := make(chan struct{})
	subRelease := make(chan struct{})
	fr.subscribeSnapshotFn = func(sid string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
		unsub := fr.Subscribe(sid, fn)
		close(subEntered)
		<-subRelease
		return &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "Opened",
			Seq:       1,
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
		}, unsub, nil
	}

	cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 20 * time.Millisecond})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.ConflictMsg)
	}, 400, 200)
	defer tt.Close()

	cs.OpenAndBind("s1", runner.OpenOptions{})
	<-subEntered
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Seq:       2,
		Kind:      runner.SessionEventConflict,
		Message:   "post-subscribe conflict",
	})
	close(subRelease)

	waitFor(t, tt, time.Second, func() bool {
		return cs.ConflictMsg.Peek() == "post-subscribe conflict"
	}, "post-subscribe conflict preserved after commit")
}

func TestChatStateOpenAndBindFailurePreservesActiveSessionAndReloadIsolation(t *testing.T) {
	fr := newFakeChatRunner()
	bOpenEntered := make(chan struct{})
	bOpenRelease := make(chan struct{})
	reloadAEntered := make(chan struct{})
	reloadARelease := make(chan struct{})

	fr.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		switch sid {
		case "missing":
			return nil, &session.MissingCwdError{SessionID: sid, OriginalCwd: "/gone"}
		case "err":
			return nil, errors.New("disk error")
		case "sB":
			close(bOpenEntered)
			<-bOpenRelease
			return &runner.SessionSnapshot{
				SessionID: "sB",
				Title:     "Session B",
				Status:    runner.SessionStatus{SessionID: "sB", State: runner.StateIdle},
			}, nil
		}
		return nil, errors.New("unexpected")
	}
	fr.reloadFn = func(_ context.Context, sid string) (*runner.SessionSnapshot, error) {
		if sid == "sA" {
			close(reloadAEntered)
			<-reloadARelease
			return &runner.SessionSnapshot{
				SessionID: "sA",
				Title:     "Stale Reload A",
				Status:    runner.SessionStatus{SessionID: "sA", State: runner.StateIdle},
			}, nil
		}
		return nil, errors.New("unexpected reload")
	}

	var missingSeen string
	cs := NewChatState(fr, ChatStateOptions{
		CoalesceInterval: 5 * time.Millisecond,
		OnMissingCwd:     func(sid string, _ *session.MissingCwdError) { missingSeen = sid },
	})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "sA",
		Title:     "Session A",
		Status:    runner.SessionStatus{SessionID: "sA", State: runner.StateAwaitingApproval},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:        "a1",
					Kind:      timeline.ItemAssistant,
					Assistant: &timeline.AssistantItem{Text: "part1", Streaming: true},
				},
				{
					ID:       "approval:ap1",
					Kind:     timeline.ItemApproval,
					Approval: &timeline.ApprovalItem{ApprovalID: "ap1", ToolName: "bash", Status: timeline.ApprovalPending},
				},
			},
		},
	})

	// Failing OpenAndBind(missing) and OpenAndBind(err) must keep sA subscribed and live.
	cs.OpenAndBind("missing", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool { return missingSeen == "missing" }, "missing cwd callback")
	cs.OpenAndBind("err", runner.OpenOptions{})
	time.Sleep(20 * time.Millisecond)
	tt.Frame()

	if cs.SessionID.Peek() != "sA" || fr.activeSubs.Load() != 1 {
		t.Fatalf("expected sA active with 1 sub, got sid=%q subs=%d", cs.SessionID.Peek(), fr.activeSubs.Load())
	}

	// Emit delta + approval resolution for sA and verify both arrive.
	apResolved := timeline.Item{
		ID:       "approval:ap1",
		Kind:     timeline.ItemApproval,
		Approval: &timeline.ApprovalItem{ApprovalID: "ap1", ToolName: "bash", Status: timeline.ApprovalAllowed, Scope: agent.ApprovalScopeOnce},
	}
	fr.emit("sA", runner.SessionEvent{SessionID: "sA", Kind: runner.SessionEventPatch, Patch: &timeline.Patch{Op: timeline.OpUpdate, Item: &apResolved}})
	waitFor(t, tt, time.Second, func() bool {
		return cs.Items.Peek()[1].Approval.Peek().Status == timeline.ApprovalAllowed
	}, "sA approval resolution still delivered after failed switch")

	// Start OpenAndBind(sB) and concurrently trigger ReloadCurrent() for sA.
	cs.OpenAndBind("sB", runner.OpenOptions{})
	<-bOpenEntered
	cs.ReloadCurrent()
	<-reloadAEntered

	// Let sB finish and commit first, then release stale reload of sA.
	close(bOpenRelease)
	waitFor(t, tt, time.Second, func() bool { return cs.SessionID.Peek() == "sB" && cs.Title.Peek() == "Session B" }, "sB committed")
	close(reloadARelease)
	time.Sleep(30 * time.Millisecond)
	tt.Frame()

	if cs.SessionID.Peek() != "sB" || cs.Title.Peek() != "Session B" {
		t.Fatalf("stale sA reload corrupted sB: sid=%q title=%q", cs.SessionID.Peek(), cs.Title.Peek())
	}
}

func TestChatStateSubscribeSnapshotBoundary(t *testing.T) {
	t.Run("events emitted during SubscribeSnapshot replay on top of baseline", func(t *testing.T) {
		fr := newFakeChatRunner()
		subEntered := make(chan struct{})
		subRelease := make(chan struct{})
		fr.subscribeSnapshotFn = func(sid string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
			unsub := fr.Subscribe(sid, fn)
			if sid != "sB" {
				return &runner.SessionSnapshot{
					SessionID: sid,
					Title:     "Session A",
					Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
				}, unsub, nil
			}
			staleSnap := &runner.SessionSnapshot{
				SessionID: sid,
				Title:     "Session B",
				Seq:       1,
				Status:    runner.SessionStatus{SessionID: sid, State: runner.StateRunning},
				Timeline: timeline.Snapshot{
					Items: []timeline.Item{
						{ID: "a1", Kind: timeline.ItemAssistant, Assistant: &timeline.AssistantItem{Text: "old", Streaming: true}},
					},
				},
			}
			close(subEntered)
			<-subRelease
			return staleSnap, unsub, nil
		}

		cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
		tt := ui.NewTester(func() {
			cs.Bind(ui.Current())
			ui.OnCleanup(cs.Dispose)
			ui.Text(cs.Title)
		}, 400, 200)
		defer tt.Close()

		bindFake(cs, fr, &runner.SessionSnapshot{
			SessionID: "sA",
			Title:     "Session A",
			Status:    runner.SessionStatus{SessionID: "sA", State: runner.StateIdle},
		})

		cs.OpenAndBind("sB", runner.OpenOptions{})
		<-subEntered

		finalItem := timeline.Item{ID: "a1", Kind: timeline.ItemAssistant, Assistant: &timeline.AssistantItem{Text: "final", Streaming: false}}
		apItem := timeline.Item{ID: "approval:ap1", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap1", ToolName: "bash", Status: timeline.ApprovalPending}}
		idle := runner.SessionStatus{SessionID: "sB", State: runner.StateIdle}
		fr.emit("sB", runner.SessionEvent{SessionID: "sB", Seq: 2, Kind: runner.SessionEventPatch, Patch: &timeline.Patch{Op: timeline.OpUpdate, Item: &finalItem}})
		fr.emit("sB", runner.SessionEvent{SessionID: "sB", Seq: 3, Kind: runner.SessionEventPatch, Patch: &timeline.Patch{Op: timeline.OpAppend, Item: &apItem}})
		fr.emit("sB", runner.SessionEvent{SessionID: "sB", Seq: 4, Kind: runner.SessionEventStatus, Status: &idle})

		// Before commit, sA UI must not be polluted by sB's buffered events.
		tt.Frame()
		if cs.SessionID.Peek() != "sA" || len(cs.Items.Peek()) != 0 {
			t.Fatalf("pre-commit sB events leaked into sA: sid=%q items=%d", cs.SessionID.Peek(), len(cs.Items.Peek()))
		}

		close(subRelease)
		waitFor(t, tt, time.Second, func() bool {
			items := cs.Items.Peek()
			return cs.SessionID.Peek() == "sB" && len(items) == 2 && items[0].Text.Peek() == "final" && cs.Status.Peek().State == runner.StateIdle
		}, "sB committed with replayed post-snapshot events")
	})

	t.Run("stale pre-snapshot Seq events are dropped", func(t *testing.T) {
		fr := newFakeChatRunner()
		cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
		tt := ui.NewTester(func() {
			cs.Bind(ui.Current())
			ui.OnCleanup(cs.Dispose)
			ui.Text(cs.Title)
		}, 400, 200)
		defer tt.Close()

		bindFake(cs, fr, &runner.SessionSnapshot{
			SessionID: "s1",
			Seq:       5,
			Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
			Timeline: timeline.Snapshot{
				Items: []timeline.Item{
					{ID: "a1", Kind: timeline.ItemAssistant, Assistant: &timeline.AssistantItem{Text: "final text", Streaming: false}},
				},
			},
		})

		oldItem := timeline.Item{ID: "a1", Kind: timeline.ItemAssistant, Assistant: &timeline.AssistantItem{Text: "old text", Streaming: true}}
		fr.emit("s1", runner.SessionEvent{SessionID: "s1", Seq: 3, Kind: runner.SessionEventPatch, Patch: &timeline.Patch{Op: timeline.OpUpdate, Item: &oldItem}})
		time.Sleep(15 * time.Millisecond)
		tt.Frame()

		if got := cs.Items.Peek()[0].Text.Peek(); got != "final text" {
			t.Fatalf("stale Seq=3 event regressed snapshot Seq=5: got %q", got)
		}
	})

	t.Run("SessionEventDeleted during commit is not swallowed", func(t *testing.T) {
		fr := newFakeChatRunner()
		subEntered := make(chan struct{})
		subRelease := make(chan struct{})
		fr.subscribeSnapshotFn = func(sid string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
			unsub := fr.Subscribe(sid, fn)
			close(subEntered)
			<-subRelease
			return &runner.SessionSnapshot{SessionID: sid, Title: "ToDelete", Seq: 1, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, unsub, nil
		}

		cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
		tt := ui.NewTester(func() {
			cs.Bind(ui.Current())
			ui.OnCleanup(cs.Dispose)
			ui.Text(cs.Title)
		}, 400, 200)
		defer tt.Close()

		cs.OpenAndBind("sDel", runner.OpenOptions{})
		<-subEntered
		fr.emit("sDel", runner.SessionEvent{SessionID: "sDel", Kind: runner.SessionEventDeleted})
		close(subRelease)
		waitFor(t, tt, time.Second, func() bool {
			return cs.SessionID.Peek() == "" && len(cs.Items.Peek()) == 0
		}, "deleted event honored after commit")
	})
}

func TestChatStatePinSerializationAndDisposeRelease(t *testing.T) {
	fr := newFakeChatRunner()
	openAEntered := make(chan struct{})
	openARelease := make(chan struct{})
	fr.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		if sid == "sA" {
			close(openAEntered)
			<-openARelease
		}
		return &runner.SessionSnapshot{SessionID: sid, Title: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
	}

	cs := NewChatState(fr, ChatStateOptions{})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	cs.OpenAndBind("sA", runner.OpenOptions{})
	<-openAEntered

	cs.OpenAndBind("sB", runner.OpenOptions{})
	waitFor(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		p := fr.pinnedID
		fr.mu.Unlock()
		return cs.SessionID.Peek() == "sB" && p == "sB"
	}, "sB pinned")

	close(openARelease)
	time.Sleep(30 * time.Millisecond)
	tt.Frame()

	fr.mu.Lock()
	pinned := fr.pinnedID
	fr.mu.Unlock()
	if pinned != "sB" {
		t.Fatalf("stale OpenAndBind(sA) overwrote pin: got %q, want sB", pinned)
	}

	cs.Dispose()
	fr.mu.Lock()
	pinnedAfterDispose := fr.pinnedID
	fr.mu.Unlock()
	if pinnedAfterDispose != "" {
		t.Fatalf("expected Dispose to clear pin, got %q", pinnedAfterDispose)
	}
}

func TestChatStateActionRoutingBlockedWhileBackgroundCommitPending(t *testing.T) {
	fr := newFakeChatRunner()
	pinBEntered := make(chan struct{})
	pinBRelease := make(chan struct{})
	fr.pinFn = func(sid string) {
		if sid == "sB" {
			close(pinBEntered)
			<-pinBRelease
		}
	}
	fr.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		return &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "Title-" + sid,
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
		}, nil
	}

	cs := NewChatState(fr, ChatStateOptions{})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "sA",
		Title:     "Session A",
		Status:    runner.SessionStatus{SessionID: "sA", State: runner.StateAwaitingApproval},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:       "approval:apA",
					Kind:     timeline.ItemApproval,
					Approval: &timeline.ApprovalItem{ApprovalID: "apA", ToolName: "bash", Status: timeline.ApprovalPending},
				},
			},
		},
	})

	// Start switching to sB; block inside syncPinned after commitSession updated activeSessionID=sB
	// but before flush(genB) ran on the UI thread (so sA is still visible!).
	cs.OpenAndBind("sB", runner.OpenOptions{})
	<-pinBEntered

	// Clicking approve/reload on the still-visible sA must NOT route to sB.
	cs.ResolveApproval("apA", agent.ApprovalDecision{Allow: true, Scope: agent.ApprovalScopeOnce})
	cs.ReloadCurrent()
	time.Sleep(20 * time.Millisecond)

	fr.mu.Lock()
	resCalls := len(fr.resolveCalls)
	fr.mu.Unlock()
	if resCalls != 0 {
		t.Fatalf("expected 0 ResolveApproval calls while commit pending, got %d", resCalls)
	}
	if got := fr.reloadCalls.Load(); got != 0 {
		t.Fatalf("expected 0 ReloadSession calls while commit pending, got %d", got)
	}

	close(pinBRelease)
	waitFor(t, tt, time.Second, func() bool {
		return cs.SessionID.Peek() == "sB"
	}, "sB flushed to UI")
}

func TestChatStateSubscribeSnapshotErrorDoesNotFallbackOrPin(t *testing.T) {
	fr := newFakeChatRunner()
	fr.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		return &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "StaleOpen-" + sid,
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
		}, nil
	}
	fr.subscribeSnapshotFn = func(sid string, _ func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
		if sid == "gone" {
			return nil, nil, runner.ErrSessionNotOpen
		}
		if sid == "closed" {
			return nil, nil, agent.ErrSessionClosed
		}
		unsub := fr.Subscribe(sid, func(runner.SessionEvent) {})
		return &runner.SessionSnapshot{
			SessionID: sid,
			Title:     "Alive-" + sid,
			Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
		}, unsub, nil
	}

	cs := NewChatState(fr, ChatStateOptions{})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "sA",
		Title:     "Session A",
		Status:    runner.SessionStatus{SessionID: "sA", State: runner.StateIdle},
	})

	// OpenAndBind where SubscribeSnapshot returns ErrSessionNotOpen must NOT publish or pin "gone".
	cs.OpenAndBind("gone", runner.OpenOptions{})
	time.Sleep(25 * time.Millisecond)
	tt.Frame()
	if cs.SessionID.Peek() != "sA" {
		t.Fatalf("expected sA kept when SubscribeSnapshot failed, got %q", cs.SessionID.Peek())
	}
	fr.mu.Lock()
	pinned := fr.pinnedID
	fr.mu.Unlock()
	if pinned == "gone" {
		t.Fatal("must not pin session whose SubscribeSnapshot failed")
	}

	// BindExisting where SubscribeSnapshot returns ErrSessionClosed must NOT overwrite sA.
	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "closed",
		Title:     "Closed",
		Status:    runner.SessionStatus{SessionID: "closed", State: runner.StateIdle},
	})
	if cs.SessionID.Peek() != "sA" {
		t.Fatalf("expected sA kept when BindExisting SubscribeSnapshot failed, got %q", cs.SessionID.Peek())
	}
}

func TestChatStateStaleEpochEventsDroppedAfterReload(t *testing.T) {
	fr := newFakeChatRunner()
	cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.ConflictMsg)
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "v1",
		Epoch:     1,
		Seq:       10,
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})

	// Reload advances handle epoch to 2 and resets Seq to 1.
	reloaded := &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "v2",
		Epoch:     2,
		Seq:       1,
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	}
	fr.emit("s1", runner.SessionEvent{SessionID: "s1", Epoch: 2, Seq: 1, Kind: runner.SessionEventReloaded, Snapshot: reloaded})
	waitFor(t, tt, time.Second, func() bool { return cs.Title.Peek() == "v2" }, "reloaded epoch 2")

	// Late event from epoch 1 with much higher Seq=999 must be dropped.
	fr.emit("s1", runner.SessionEvent{SessionID: "s1", Epoch: 1, Seq: 999, Kind: runner.SessionEventConflict, Message: "old epoch conflict"})
	time.Sleep(15 * time.Millisecond)
	tt.Frame()
	if got := cs.ConflictMsg.Peek(); got != "" {
		t.Fatalf("expected old epoch conflict dropped, got %q", got)
	}

	// Same-epoch Reloaded with Seq <= baselineSeq must also be dropped.
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Epoch:     2,
		Seq:       1,
		Kind:      runner.SessionEventReloaded,
		Snapshot: &runner.SessionSnapshot{
			SessionID: "s1",
			Title:     "stale same-epoch reload",
			Epoch:     2,
			Seq:       1,
			Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
		},
	})
	time.Sleep(15 * time.Millisecond)
	tt.Frame()
	if got := cs.Title.Peek(); got != "v2" {
		t.Fatalf("expected stale same-epoch reload dropped, got %q", got)
	}
}

func TestChatStateDeletedInvalidatesGenAndUnsubscribes(t *testing.T) {
	fr := newFakeChatRunner()
	cs := NewChatState(fr, ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.ConflictMsg)
	}, 400, 200)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "Alive",
		Epoch:     1,
		Seq:       2,
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})

	// Capture the registered subscriber callback as emitSession would before DeleteSession completes.
	fr.mu.Lock()
	var captured func(runner.SessionEvent)
	for _, fn := range fr.subs["s1"] {
		if fn != nil {
			captured = fn
		}
	}
	fr.mu.Unlock()
	if captured == nil {
		t.Fatal("expected active subscriber callback")
	}

	// Process Deleted and flush UI.
	captured(runner.SessionEvent{SessionID: "s1", Epoch: 1, Kind: runner.SessionEventDeleted})
	waitFor(t, tt, time.Second, func() bool {
		return cs.SessionID.Peek() == "" && fr.activeSubs.Load() == 0
	}, "deleted cleared UI and unsubscribed")

	// Now replay the late in-flight callbacks (Epoch=1, Seq > old baseline).
	captured(runner.SessionEvent{SessionID: "s1", Epoch: 1, Seq: 5, Kind: runner.SessionEventConflict, Message: "ghost conflict"})
	ghostItem := timeline.Item{ID: "a-ghost", Kind: timeline.ItemAssistant, Assistant: &timeline.AssistantItem{Text: "ghost"}}
	captured(runner.SessionEvent{SessionID: "s1", Epoch: 1, Seq: 6, Kind: runner.SessionEventPatch, Patch: &timeline.Patch{Op: timeline.OpAppend, Item: &ghostItem}})
	ghostStatus := runner.SessionStatus{SessionID: "s1", State: runner.StateRunning, HasConflict: true}
	captured(runner.SessionEvent{SessionID: "s1", Epoch: 1, Seq: 7, Kind: runner.SessionEventStatus, Status: &ghostStatus})
	time.Sleep(15 * time.Millisecond)
	tt.Frame()

	if cs.SessionID.Peek() != "" || len(cs.Items.Peek()) != 0 || cs.ConflictMsg.Peek() != "" || cs.Status.Peek().State != runner.StateIdle {
		t.Fatalf("late callbacks revived deleted UI: sid=%q items=%d conflict=%q status=%v",
			cs.SessionID.Peek(), len(cs.Items.Peek()), cs.ConflictMsg.Peek(), cs.Status.Peek().State)
	}
}

func TestChatStateOpenAndBindDoesNotPinOnError(t *testing.T) {
	fr := newFakeChatRunner()
	fr.openFn = func(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
		return nil, &session.MissingCwdError{SessionID: sid, OriginalCwd: "/missing"}
	}
	cs := NewChatState(fr, ChatStateOptions{})
	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ui.Text(cs.Title)
	}, 400, 200)
	defer tt.Close()

	cs.OpenAndBind("missing-pin", runner.OpenOptions{})
	time.Sleep(30 * time.Millisecond)
	tt.Frame()

	fr.mu.Lock()
	pinned := fr.pinnedID
	fr.mu.Unlock()
	if pinned != "" {
		t.Fatalf("expected failed OpenAndBind not to pin session, got %q", pinned)
	}
}
