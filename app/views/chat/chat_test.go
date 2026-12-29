package chat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

type fakeRunner struct {
	mu           sync.Mutex
	snaps        map[string]*runner.SessionSnapshot
	subs         map[string][]func(runner.SessionEvent)
	resolveFn    func(sessionID, approvalID string, dec agent.ApprovalDecision) error
	reloadFn     func(ctx context.Context, sessionID string) (*runner.SessionSnapshot, error)
	exportFn     func(ctx context.Context, sessionID, outPath string, opts session.ExportOptions) error
	resolveCalls []struct {
		sid, aid string
		dec      agent.ApprovalDecision
	}
	reloadCalls atomic.Int64
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		snaps: make(map[string]*runner.SessionSnapshot),
		subs:  make(map[string][]func(runner.SessionEvent)),
	}
}

func bindFake(cs *state.ChatState, fr *fakeRunner, snap *runner.SessionSnapshot) {
	fr.mu.Lock()
	fr.snaps[snap.SessionID] = snap
	fr.mu.Unlock()
	cs.BindExisting(snap)
}

func (f *fakeRunner) OpenSession(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}

func (f *fakeRunner) Snapshot(string) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}

func (f *fakeRunner) SwitchBranch(_ context.Context, sid, targetLeafID string, _ bool) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, LeafID: targetLeafID, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}

func (f *fakeRunner) EditFromEntry(context.Context, string, string, runner.SendRequest, bool) error {
	return nil
}

func (f *fakeRunner) ForkSession(_ context.Context, sid, _ string, opts session.ForkOptions) (*session.Summary, error) {
	return &session.Summary{ID: "forked-" + sid, Cwd: opts.Cwd, Title: opts.Title}, nil
}

func (f *fakeRunner) ExportSessionToFile(ctx context.Context, sid, outPath string, opts session.ExportOptions) error {
	if f.exportFn != nil {
		return f.exportFn(ctx, sid, outPath, opts)
	}
	return nil
}

func (f *fakeRunner) ReloadSession(ctx context.Context, sid string) (*runner.SessionSnapshot, error) {
	f.reloadCalls.Add(1)
	if f.reloadFn != nil {
		return f.reloadFn(ctx, sid)
	}
	return &runner.SessionSnapshot{
		SessionID: sid,
		Title:     "Reloaded Session",
		Status:    runner.SessionStatus{SessionID: sid, State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:        "a-reloaded",
					Kind:      timeline.ItemAssistant,
					Assistant: &timeline.AssistantItem{Text: "synced content", Streaming: false, Model: "claude-sonnet-4"},
				},
			},
		},
	}, nil
}

func (f *fakeRunner) ResolveApproval(sid, aid string, dec agent.ApprovalDecision) error {
	f.mu.Lock()
	f.resolveCalls = append(f.resolveCalls, struct {
		sid, aid string
		dec      agent.ApprovalDecision
	}{sid: sid, aid: aid, dec: dec})
	fn := f.resolveFn
	f.mu.Unlock()
	if fn != nil {
		return fn(sid, aid, dec)
	}
	return nil
}

func (f *fakeRunner) resolveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.resolveCalls)
}

func (f *fakeRunner) Subscribe(sid string, fn func(runner.SessionEvent)) func() {
	f.mu.Lock()
	idx := len(f.subs[sid])
	f.subs[sid] = append(f.subs[sid], fn)
	f.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			if idx < len(f.subs[sid]) {
				f.subs[sid][idx] = nil
			}
			f.mu.Unlock()
		})
	}
}

func (f *fakeRunner) SubscribeSnapshot(sid string, fn func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	unsub := f.Subscribe(sid, fn)
	f.mu.Lock()
	snap := f.snaps[sid]
	f.mu.Unlock()
	if snap == nil {
		unsub()
		return nil, nil, runner.ErrSessionNotOpen
	}
	return snap, unsub, nil
}

func (f *fakeRunner) UnpinOwner(string)         {}
func (f *fakeRunner) PinSession(string, string) {}

func (f *fakeRunner) emit(sid string, ev runner.SessionEvent) {
	f.mu.Lock()
	fns := slices.Clone(f.subs[sid])
	f.mu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn(ev)
		}
	}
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

func advanceReveal(tt *ui.Tester) {
	for range 12 {
		tt.Advance(60 * time.Millisecond)
		tt.Frame()
	}
}

func makePNGBase64(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 10, G: 120, B: 220, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// DoD #1: 50 streaming MessageDeltaEvents reuse the same row instance, then
// MessageEndEvent overwrites with authoritative text and shows model + copy button.
func TestChatViewStreamingDoesNotRebuildRow(t *testing.T) {
	fr := newFakeRunner()
	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	var mounts atomic.Int64
	var mountedRow *state.TimelineRow

	tt := ui.NewTester(func() {
		viewWithOptions(cs, nil, Options{MarkdownOptions: NewMarkdownOptions()}, func(r *state.TimelineRow) {
			if r.ID == "a1" {
				mounts.Add(1)
				mountedRow = r
			}
		})
	}, 960, 640)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "Stream Test",
		Model:     "claude-opus-4",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateRunning},
	})
	tt.Frame()

	var sb strings.Builder
	for i := range 50 {
		sb.WriteString("tok ")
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
		if i%10 == 0 {
			time.Sleep(8 * time.Millisecond)
			tt.Frame()
		}
	}

	waitFrame(t, tt, time.Second, func() bool {
		items := cs.Items.Peek()
		return len(items) == 1 && items[0].Text.Peek() == sb.String()
	}, "50 deltas applied")

	if got := mounts.Load(); got != 1 {
		t.Fatalf("expected assistant row mounted once, got %d", got)
	}
	rowBeforeEnd := cs.Items.Peek()[0]
	if mountedRow != rowBeforeEnd {
		t.Fatal("mounted row pointer mismatch")
	}

	// Send authoritative MessageEndEvent.
	endItem := timeline.Item{
		ID:        "a1",
		Kind:      timeline.ItemAssistant,
		Assistant: &timeline.AssistantItem{Text: "Final authoritative reply.", Streaming: false, Model: "claude-opus-4"},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpUpdate, Item: &endItem},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return rowBeforeEnd.Done.Peek() && rowBeforeEnd.Text.Peek() == "Final authoritative reply."
	}, "MessageEnd applied")
	advanceReveal(tt)

	if cs.Items.Peek()[0] != rowBeforeEnd || mounts.Load() != 1 {
		t.Fatalf("expected row reused after MessageEnd, mounts=%d", mounts.Load())
	}
	if !tt.HasText("Final authoritative reply.") {
		t.Fatalf("expected authoritative text rendered, texts=%v", tt.Texts())
	}
	if !tt.HasText("claude-opus-4") || !tt.HasText("复制回复") {
		t.Fatalf("expected model label and copy button after reveal, texts=%v", tt.Texts())
	}
	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
}

// DoD #2: ThinkingBlock starts collapsed, preserves manual expansion across new
// deltas and completion, and shows duration when >= 1s.
func TestChatViewThinkingPreservesExpandedState(t *testing.T) {
	fr := newFakeRunner()
	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)
	defer tt.Close()

	start := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "Thinking",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateRunning},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:   "th1",
					Kind: timeline.ItemThinking,
					Thinking: &timeline.ThinkingItem{
						Text:      "step one",
						Streaming: true,
						StartedAt: start,
					},
				},
			},
		},
	})
	tt.Frame()

	if tt.HasText("step one") {
		t.Fatal("expected thinking body collapsed by default")
	}
	if err := tt.Click("思考中…（8 字）"); err != nil {
		t.Fatalf("click thinking header: %v", err)
	}
	tt.Frame()
	if !tt.HasText("step one") {
		t.Fatalf("expected thinking body visible after expand, texts=%v", tt.Texts())
	}

	// Push another delta and then finish (>= 1s duration).
	more := timeline.Item{
		ID:   "th1",
		Kind: timeline.ItemThinking,
		Thinking: &timeline.ThinkingItem{
			Text:      "step one and step two",
			Streaming: true,
			StartedAt: start,
		},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpUpdate, Item: &more},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("step one and step two")
	}, "thinking delta visible while expanded")

	done := timeline.Item{
		ID:   "th1",
		Kind: timeline.ItemThinking,
		Thinking: &timeline.ThinkingItem{
			Text:      "step one and step two done",
			Streaming: false,
			StartedAt: start,
			EndedAt:   start.Add(3 * time.Second),
		},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpUpdate, Item: &done},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("step one and step two done") && tt.HasText("3s")
	}, "completed thinking remains expanded with duration")

	if !cs.Items.Peek()[0].Expanded.Peek() {
		t.Fatal("expected row.Expanded to remain true")
	}
	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
}

// DoD #3: ToolCall status lifecycle, inline subagent progress, and 8 KiB output truncation.
func TestChatViewToolCallSubagentAndTruncation(t *testing.T) {
	fr := newFakeRunner()
	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateRunning},
	})
	tt.Frame()

	start := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	args := json.RawMessage(`{"command":"go test ./..."}`)
	startItem := timeline.Item{
		ID:   "tool:t1",
		Kind: timeline.ItemToolCall,
		ToolCall: &timeline.ToolCallItem{
			ToolCallID:       "t1",
			ToolName:         "bash",
			Arguments:        args,
			SubagentActivity: "running unit tests",
			SubagentTokens:   420,
			Status:           timeline.ToolRunning,
			StartedAt:        start,
		},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpAppend, Item: &startItem},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("go test ./...") && tt.HasText("running unit tests")
	}, "tool start and inline subagent activity visible while collapsed")

	// Update with 12 KiB output and finish.
	tailMarker := "UNIQUE_TAIL_MARKER_12K"
	bigOutput := strings.Repeat("x", 12*1024) + tailMarker
	endItem := timeline.Item{
		ID:   "tool:t1",
		Kind: timeline.ItemToolCall,
		ToolCall: &timeline.ToolCallItem{
			ToolCallID:  "t1",
			ToolName:    "bash",
			Arguments:   args,
			FinalOutput: bigOutput,
			Status:      timeline.ToolCompleted,
			StartedAt:   start,
			EndedAt:     start.Add(1500 * time.Millisecond),
		},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpUpdate, Item: &endItem},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("完成") && tt.HasText("1.5s")
	}, "tool completed badge and duration")

	if err := tt.Click("bash go test ./..."); err != nil {
		t.Fatalf("expand tool card: %v", err)
	}
	tt.Frame()

	if !tt.HasText("输出已截断") || !tt.HasText("显示全部") {
		t.Fatalf("expected truncation notice and Show All button, texts=%v", tt.Texts())
	}
	if tt.HasText(tailMarker) {
		t.Fatal("tail marker should be truncated before clicking Show All")
	}

	// Scroll down inside the virtualized list if the 8 KiB preview pushed the button below the viewport.
	var clickErr error
	for range 20 {
		tt.Frame()
		clickErr = tt.Click("显示全部")
		if clickErr == nil {
			break
		}
		tt.Scroll(ui.Point{X: 480, Y: 320}, 0, 400)
	}
	if clickErr != nil {
		t.Fatalf("click show all: %v", clickErr)
	}
	tt.Frame()

	if !tt.HasText(tailMarker) {
		t.Fatal("expected tail marker visible after clicking Show All")
	}
	if !tt.HasText("收起") {
		t.Fatal("expected button label changed to Collapse")
	}
	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
}

// DoD #4: Approval card shows 4 buttons, prevents double-click, handles errors,
// and collapses to a single-line status bar on Allowed/Denied/Aborted.
func TestChatViewApprovalCardDoubleClickAndTerminalStates(t *testing.T) {
	fr := newFakeRunner()
	blockCh := make(chan struct{})
	enteredCh := make(chan struct{}, 1)
	var returnErr atomic.Bool
	fr.resolveFn = func(_, _ string, _ agent.ApprovalDecision) error {
		select {
		case enteredCh <- struct{}{}:
		default:
		}
		<-blockCh
		if returnErr.Load() {
			return errors.New("network failure")
		}
		return nil
	}

	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateAwaitingApproval},
	})
	apItem := timeline.Item{
		ID:   "approval:ap1",
		Kind: timeline.ItemApproval,
		Approval: &timeline.ApprovalItem{
			ApprovalID: "ap1",
			ToolCallID: "t1",
			ToolName:   "bash",
			Summary:    "go test ./...",
			Arguments:  json.RawMessage(`{"command":"go test ./..."}`),
			WorkingDir: "/repo",
			Status:     timeline.ApprovalPending,
		},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpAppend, Item: &apItem},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("仅允许本次") && tt.HasText("更多允许范围") && tt.HasText("拒绝") && tt.HasText("允许执行这条命令吗？")
	}, "redesigned approval buttons visible")

	// Open "更多允许范围" popover -> click "信任此目录…" -> opens secondary confirm modal.
	if err := tt.Click("更多允许范围"); err != nil {
		t.Fatalf("open scope popover: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("允许本会话") && tt.HasText("信任此目录…")
	}, "scope popover items visible")
	if err := tt.Click("信任此目录…"); err != nil {
		t.Fatalf("click trust directory option: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("信任此项目目录？") && tt.HasText("确认信任此目录") && tt.HasText("取消")
	}, "trust confirmation dialog visible")

	if err := tt.Click("确认信任此目录"); err != nil {
		t.Fatalf("click confirm trust directory: %v", err)
	}
	tt.Frame()
	if !cs.Items.Peek()[0].Approval.Peek().Submitting {
		t.Fatal("expected Submitting=true immediately after confirm")
	}

	// Second click while in-flight must NOT call ResolveApproval again.
	_ = tt.Click("确认信任此目录")
	_ = tt.Click("仅允许本次")
	select {
	case <-enteredCh:
	case <-time.After(time.Second):
		t.Fatal("ResolveApproval was not called")
	}
	returnErr.Store(true)
	close(blockCh)

	waitFrame(t, tt, time.Second, func() bool {
		return !cs.Items.Peek()[0].Approval.Peek().Submitting && tt.HasText("审批提交失败")
	}, "Submitting reset with inline error on failure")

	if got := fr.resolveCount(); got != 1 {
		t.Fatalf("expected exactly 1 ResolveApproval call, got %d", got)
	}
	if fr.resolveCalls[0].dec.Allow != true || fr.resolveCalls[0].dec.Scope != agent.ApprovalScopeDirectory {
		t.Fatalf("unexpected approval decision: %+v", fr.resolveCalls[0].dec)
	}

	// Resolve as Allowed -> single-line bar.
	allowed := apItem
	allowedCopy := *apItem.Approval
	allowedCopy.Status = timeline.ApprovalAllowed
	allowedCopy.Scope = agent.ApprovalScopeDirectory
	allowed.Approval = &allowedCopy
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpUpdate, Item: &allowed},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("✓ 已允许（信任该目录）· bash: go test ./...")
	}, "allowed terminal bar")

	// Also verify Denied and Aborted renderings.
	denied := timeline.Item{
		ID:   "approval:ap2",
		Kind: timeline.ItemApproval,
		Approval: &timeline.ApprovalItem{
			ApprovalID: "ap2",
			ToolName:   "write",
			Summary:    "main.go",
			Status:     timeline.ApprovalDenied,
		},
	}
	aborted := timeline.Item{
		ID:   "approval:ap3",
		Kind: timeline.ItemApproval,
		Approval: &timeline.ApprovalItem{
			ApprovalID: "ap3",
			ToolName:   "edit",
			Status:     timeline.ApprovalAborted,
		},
	}
	fr.emit("s1", runner.SessionEvent{SessionID: "s1", Kind: runner.SessionEventPatch, Patch: &timeline.Patch{Op: timeline.OpAppend, Item: &denied}})
	fr.emit("s1", runner.SessionEvent{SessionID: "s1", Kind: runner.SessionEventPatch, Patch: &timeline.Patch{Op: timeline.OpAppend, Item: &aborted}})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("✕ 已拒绝 · write: main.go") && tt.HasText("⊘ 已随运行中止取消 · edit")
	}, "denied and aborted terminal bars")

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
}

// DoD #5: External conflict banner appears and clicking Reload invokes ReloadSession.
func TestChatViewConflictBannerAndReload(t *testing.T) {
	fr := newFakeRunner()
	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "Before Reload",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})
	tt.Frame()

	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventConflict,
		Message:   "会话已被 CLI 修改",
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("会话已被 CLI 修改") && tt.HasText("重新加载")
	}, "conflict banner visible")

	if err := tt.Click("重新加载"); err != nil {
		t.Fatalf("click reload: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return fr.reloadCalls.Load() == 1 && cs.ConflictMsg.Peek() == "" && cs.Title.Peek() == "Reloaded Session"
	}, "reloaded and conflict cleared")

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
}

// DoD #6: Closing the view during high-frequency concurrent updates is safe under -race.
func TestChatViewOnCleanupSafetyUnderRace(t *testing.T) {
	fr := newFakeRunner()
	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 2 * time.Millisecond})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)

	validPNG := makePNGBase64(t)
	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Title:     "Race",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateRunning},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:   "u1",
					Kind: timeline.ItemUser,
					User: &timeline.UserItem{
						Text:   "img",
						Images: []timeline.ImageRef{{MIMEType: "image/png", Data: validPNG}},
					},
				},
			},
		},
	})
	tt.Frame()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				it := timeline.Item{
					ID:        "a1",
					Kind:      timeline.ItemAssistant,
					Assistant: &timeline.AssistantItem{Text: "chunk", Streaming: true},
				}
				fr.emit("s1", runner.SessionEvent{
					SessionID: "s1",
					Kind:      runner.SessionEventPatch,
					Patch:     &timeline.Patch{Op: timeline.OpUpdate, Item: &it},
				})
				if i%5 == 0 {
					st := runner.SessionStatus{SessionID: "s1", State: runner.StateRunning}
					fr.emit("s1", runner.SessionEvent{
						SessionID: "s1",
						Kind:      runner.SessionEventStatus,
						Status:    &st,
					})
				}
				if id == 0 && i == 20 {
					time.Sleep(time.Millisecond)
				}
			}
		}(g)
	}

	time.Sleep(20 * time.Millisecond)
	tt.Frame()
	tt.Close()
	// Keep flooding briefly after disposal.
	time.Sleep(20 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestMarkdownOnLinkAndImagePreviewAndThemeSwitch(t *testing.T) {
	opts := NewMarkdownOptions()
	for _, allowed := range []string{"http://example.com", "https://example.com", "mailto:a@b.com"} {
		if opts.OnLink(allowed) {
			t.Fatalf("expected %q allowed (return false)", allowed)
		}
	}
	for _, blocked := range []string{"javascript:alert(1)", "file:///etc/passwd", "./relative.md"} {
		if !opts.OnLink(blocked) {
			t.Fatalf("expected %q intercepted (return true)", blocked)
		}
	}

	fr := newFakeRunner()
	cs := state.NewChatState(fr, state.ChatStateOptions{})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:   "u1",
					Kind: timeline.ItemUser,
					User: &timeline.UserItem{
						Text:   "see screenshot",
						Queued: "steer",
						Images: []timeline.ImageRef{{MIMEType: "image/png", Data: makePNGBase64(t)}},
					},
				},
			},
		},
	})

	waitFrame(t, tt, 2*time.Second, func() bool {
		imgs := cs.Items.Peek()[0].Images.Peek()
		return len(imgs) == 1 && imgs[0].Decoded && !imgs[0].Failed
	}, "user image decoded")

	if !tt.HasText("插队引导") {
		t.Fatal("expected 插队引导 badge on queued user bubble")
	}
	if err := tt.Click("预览图片"); err != nil {
		t.Fatalf("open image preview dialog: %v", err)
	}
	tt.Frame()
	if !tt.HasText("关闭") {
		t.Fatalf("expected preview dialog close button, texts=%v", tt.Texts())
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("close image preview dialog: %v", err)
	}
	tt.Frame()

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

func TestChatViewNoticeBannerVariantsNoUntrackedReads(t *testing.T) {
	fr := newFakeRunner()
	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s1",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:     "n1",
					Kind:   timeline.ItemNotice,
					Notice: &timeline.NoticeItem{Kind: timeline.NoticeCompaction, Level: timeline.NoticeInfo, Title: "上下文压缩", Body: "120k → 38k"},
				},
				{
					ID:     "n2",
					Kind:   timeline.ItemNotice,
					Notice: &timeline.NoticeItem{Kind: timeline.NoticeConflict, Level: timeline.NoticeWarning, Title: "外部冲突", Body: "请刷新"},
				},
				{
					ID:     "n3",
					Kind:   timeline.ItemNotice,
					Notice: &timeline.NoticeItem{Kind: timeline.NoticeErrorKind, Level: timeline.NoticeError, Title: "错误", Body: "detail"},
				},
				{
					ID:     "n4",
					Kind:   timeline.ItemNotice,
					Notice: &timeline.NoticeItem{Kind: timeline.NoticeAbort, Level: timeline.NoticeInfo, Title: ""},
				},
				{
					ID:     "n5",
					Kind:   timeline.ItemNotice,
					Notice: &timeline.NoticeItem{Kind: timeline.NoticeQueue, Level: timeline.NoticeWarning, Title: "队列提示", Body: "warn"},
				},
			},
		},
	})
	tt.Frame()

	// Switch level on n5 from Warning to Error to confirm DynamicOn tracks Level.
	updated := timeline.Item{
		ID:     "n5",
		Kind:   timeline.ItemNotice,
		Notice: &timeline.NoticeItem{Kind: timeline.NoticeQueue, Level: timeline.NoticeError, Title: "队列错误", Body: "err"},
	}
	fr.emit("s1", runner.SessionEvent{
		SessionID: "s1",
		Kind:      runner.SessionEventPatch,
		Patch:     &timeline.Patch{Op: timeline.OpUpdate, Item: &updated},
	})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("队列错误") && tt.HasText("已中止本次生成") && tt.HasText("上下文压缩")
	}, "all notice variants rendered")

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestChatViewCrossSessionApprovalScrollWaitsForSnapshot(t *testing.T) {
	fr := newFakeRunner()
	snapB := &runner.SessionSnapshot{
		SessionID: "sess-B",
		Title:     "Session B",
		Status:    runner.SessionStatus{SessionID: "sess-B", State: runner.StateAwaitingApproval},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{ID: "approval:ap-1", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap-1", ToolName: "bash", Summary: "first", Status: timeline.ApprovalPending}},
				{ID: "approval:ap-2", Kind: timeline.ItemApproval, Approval: &timeline.ApprovalItem{ApprovalID: "ap-2", ToolName: "bash", Summary: "second", Status: timeline.ApprovalPending}},
			},
		},
	}
	fr.mu.Lock()
	fr.snaps["sess-B"] = snapB
	fr.mu.Unlock()

	cs := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	tt := ui.NewTester(func() {
		View(cs, nil)
	}, 960, 640)
	defer tt.Close()

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "sess-A",
		Title:     "Session A",
		Status:    runner.SessionStatus{SessionID: "sess-A", State: runner.StateIdle},
	})
	tt.Frame()

	cs.OpenAndScrollToApproval("sess-B", "ap-2", runner.OpenOptions{})
	waitFrame(t, tt, time.Second, func() bool {
		req := cs.ScrollToApproval.Peek()
		return cs.SessionID.Peek() == "sess-B" && req.SessionID == "sess-B" && req.ApprovalID == "ap-2" && req.FromSnapshot && len(cs.Items.Peek()) == 2
	}, "cross-session approval scroll target committed for sess-B ap-2")

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestChatViewHeroPickDirectoryRejectsStaleABACallback(t *testing.T) {
	fr := newFakeRunner()
	chat := state.NewChatState(fr, state.ChatStateOptions{CoalesceInterval: 5 * time.Millisecond})
	cs := state.NewComposerState(nil, chat, config.NewCatalog(nil))
	pickerEntered := make(chan struct{}, 1)
	pickerRelease := make(chan struct{})

	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
		ui.OnCleanup(cs.Dispose)
		ViewWithOptions(chat, nil, Options{
			ComposerState: cs,
			PickDirectory: func(string) (string, error) {
				pickerEntered <- struct{}{}
				<-pickerRelease
				return "/work/stale-from-A", nil
			},
		})
	}, 960, 720)
	defer tt.Close()

	cs.SetDraftCwd("/work/initial")
	tt.Frame()

	if err := tt.Click("选择项目目录"); err != nil {
		t.Fatalf("click hero pick dir: %v", err)
	}
	<-pickerEntered

	// Switch A -> B -> A while hero PickDirectory is blocked.
	cs.OnSessionSwitching("", "sess-B")
	cs.OnSessionSwitching("sess-B", "")
	tt.Frame()

	// Release stale directory callback: MUST NOT overwrite DraftCwd.
	close(pickerRelease)
	time.Sleep(40 * time.Millisecond)
	tt.Frame()

	if got := cs.DraftCwd.Peek(); got != "/work/initial" {
		t.Fatalf("stale hero PickDirectory overwrote DraftCwd after A -> B -> A, got %q", got)
	}
	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}
