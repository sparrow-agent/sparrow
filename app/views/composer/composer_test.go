package composer

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

type stubRunner struct {
	mu            sync.Mutex
	sendErr       error
	sends         []runner.SendRequest
	steers        []runner.SendRequest
	followUps     []runner.SendRequest
	aborts        []string
	compacts      []string
	setModelCalls []string
	setThinkCalls []string
}

func (r *stubRunner) OpenSession(_ context.Context, sid string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}
func (r *stubRunner) Snapshot(string) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}
func (r *stubRunner) ReloadSession(_ context.Context, sid string) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}
func (r *stubRunner) SwitchBranch(_ context.Context, sid, targetLeafID string, _ bool) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: sid, LeafID: targetLeafID, Status: runner.SessionStatus{SessionID: sid, State: runner.StateIdle}}, nil
}
func (r *stubRunner) EditFromEntry(context.Context, string, string, runner.SendRequest, bool) error {
	return nil
}
func (r *stubRunner) ForkSession(_ context.Context, sid, _ string, opts session.ForkOptions) (*session.Summary, error) {
	return &session.Summary{ID: "forked-" + sid, Cwd: opts.Cwd, Title: opts.Title}, nil
}
func (r *stubRunner) ExportSessionToFile(context.Context, string, string, session.ExportOptions) error {
	return nil
}
func (r *stubRunner) ResolveApproval(string, string, agent.ApprovalDecision) error { return nil }
func (r *stubRunner) Subscribe(string, func(runner.SessionEvent)) func()           { return func() {} }
func (r *stubRunner) SubscribeSnapshot(string, func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	return nil, nil, runner.ErrSessionNotOpen
}
func (r *stubRunner) UnpinOwner(string)         {}
func (r *stubRunner) PinSession(string, string) {}
func (r *stubRunner) Send(_ context.Context, _ string, req runner.SendRequest) error {
	r.mu.Lock()
	r.sends = append(r.sends, req)
	err := r.sendErr
	r.mu.Unlock()
	return err
}
func (r *stubRunner) Steer(_ context.Context, _ string, req runner.SendRequest) error {
	r.mu.Lock()
	r.steers = append(r.steers, req)
	r.mu.Unlock()
	return nil
}
func (r *stubRunner) FollowUp(_ context.Context, _ string, req runner.SendRequest) error {
	r.mu.Lock()
	r.followUps = append(r.followUps, req)
	r.mu.Unlock()
	return nil
}
func (r *stubRunner) Abort(sid string) error {
	r.mu.Lock()
	r.aborts = append(r.aborts, sid)
	r.mu.Unlock()
	return nil
}
func (r *stubRunner) SetModel(_ context.Context, _, model string, _ ...agent.SetModelOption) error {
	r.mu.Lock()
	r.setModelCalls = append(r.setModelCalls, model)
	r.mu.Unlock()
	return nil
}
func (r *stubRunner) SetThinkingLevel(_ context.Context, _, level string) error {
	r.mu.Lock()
	r.setThinkCalls = append(r.setThinkCalls, level)
	r.mu.Unlock()
	return nil
}
func (r *stubRunner) Compact(_ context.Context, sid, _ string) (*agent.CompactionResult, error) {
	r.mu.Lock()
	r.compacts = append(r.compacts, sid)
	r.mu.Unlock()
	return &agent.CompactionResult{TokensBefore: 100000, TokensAfter: 25000}, nil
}

func makePNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 20, G: 180, B: 100, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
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

func TestComposerIMEKeyRoutingAndAbortShortcut(t *testing.T) {
	fr := &stubRunner{}
	chat := state.NewChatState(fr, state.ChatStateOptions{})
	cs := state.NewComposerState(fr, chat, config.NewCatalog([]config.ModelEntry{
		{ID: "claude-sonnet-4", Label: "Sonnet 4", Provider: "anthropic"},
	}))

	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
		View(cs, chat)
	}, 960, 320)
	defer tt.Close()

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s1",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	})
	cs.OnSessionSwitching("", "s1")
	tt.Frame()

	if err := tt.Focus("Message composer"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}

	// 1. IME composing: Enter MUST NOT send.
	tt.Compose("zhongwen", 8)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	time.Sleep(15 * time.Millisecond)
	tt.Frame()
	fr.mu.Lock()
	sendsWhileComposing := len(fr.sends)
	fr.mu.Unlock()
	if sendsWhileComposing != 0 {
		t.Fatalf("expected 0 sends while IME composing, got %d", sendsWhileComposing)
	}

	// Commit composition and test idle Enter -> Send.
	tt.Type("中文")
	tt.Key(0, ui.KeyEnter)
	waitFrame(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return len(fr.sends) == 1 && fr.sends[0].Text == "中文"
	}, "idle Enter triggered Send")

	// 2. Shift+Enter inserts newline rather than sending.
	cs.Draft.Set("line1")
	tt.Frame()
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Frame()
	time.Sleep(15 * time.Millisecond)
	fr.mu.Lock()
	sendsAfterShiftEnter := len(fr.sends)
	fr.mu.Unlock()
	if sendsAfterShiftEnter != 1 {
		t.Fatalf("Shift+Enter must not send, got %d sends", sendsAfterShiftEnter)
	}

	// 3. Running state: Enter -> FollowUp, Alt+Enter -> Steer, Cmd+. -> Abort.
	chat.Status.Set(runner.SessionStatus{SessionID: "s1", State: runner.StateRunning})
	chat.Queue.Set(timeline.QueueState{SteerCount: 1, FollowUpCount: 2})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("Steer: 1") && tt.HasText("Follow-up: 2") && tt.HasText("插队引导") && tt.HasText("排队续发") && tt.HasText("中止")
	}, "running controls and queue badges visible")

	cs.Draft.Set("follow up msg")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	waitFrame(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return len(fr.followUps) == 1
	}, "running Enter triggered FollowUp")

	cs.Draft.Set("steer msg")
	tt.Frame()
	tt.Key(ui.Alt, ui.KeyEnter)
	waitFrame(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return len(fr.steers) == 1
	}, "running Alt+Enter triggered Steer")

	tt.Key(ui.Cmd, ui.KeyPeriod)
	waitFrame(t, tt, time.Second, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return len(fr.aborts) == 1 && fr.aborts[0] == "s1"
	}, "Cmd+. triggered Abort")

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestComposerPasteDropFailureRetentionAndUsageBar(t *testing.T) {
	fr := &stubRunner{sendErr: errors.New("boom")}
	chat := state.NewChatState(fr, state.ChatStateOptions{})
	cs := state.NewComposerState(fr, chat, config.NewCatalog([]config.ModelEntry{
		{ID: "claude-sonnet-4", Label: "Sonnet 4", Provider: "anthropic"},
	}))

	var pickedImgs atomic.Int64
	var trustOpened bool
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
		ViewWithOptions(cs, chat, Options{
			PickImages: func() ([]string, error) {
				pickedImgs.Add(1)
				return nil, nil
			},
			OnManageTrust: func() {
				trustOpened = true
			},
		})
	}, 960, 360)
	defer tt.Close()

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s1",
		Cwd:       "/work/demo",
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Usage: timeline.UsageSnapshot{
				ContextUsedTokens:   54000,
				ContextWindowTokens: 128000,
				ContextUsageRatio:   0.42,
				HasCacheActivity:    true,
				CacheHitRatio:       0.78,
				TotalCostUSD:        0.042,
			},
		},
	})
	cs.OnSessionSwitching("", "s1")
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("上下文 42%") && tt.HasText("$0.042") && tt.HasText("/work/demo")
	}, "compact usage bar and cwd formatted")

	// Native image picker button works off UI thread.
	if err := tt.Click("添加图片"); err != nil {
		t.Fatalf("click add image: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool { return pickedImgs.Load() == 1 }, "PickImages invoked")

	// Honest tool approval info popover (no mode switcher) links to directory trust settings.
	if err := tt.Click("工具审批"); err != nil {
		t.Fatalf("click tool approval info: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("工具审批说明") && tt.HasText("管理目录信任…")
	}, "tool approval info popover open")
	if err := tt.Click("管理目录信任…"); err != nil {
		t.Fatalf("click manage trust: %v", err)
	}
	if !trustOpened {
		t.Fatal("expected OnManageTrust invoked")
	}
	tt.Frame()

	// Read-only active session directory popover displays full cwd.
	if err := tt.Click("查看工作目录"); err != nil {
		t.Fatalf("click dir info: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("当前会话工作目录") && tt.HasText("复制目录路径")
	}, "dir info popover open")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Paste PNG from clipboard -> thumbnail preview appears.
	pngBytes := makePNGBytes(t)
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pngBytes))))
	if err := tt.Focus("Message composer"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyV)
	waitFrame(t, tt, time.Second, func() bool {
		return len(cs.Attachments.Peek()) == 1 && tt.HasText("clipboard.png")
	}, "clipboard PNG attached")

	// Drop invalid file -> inline warning shown.
	badFile := filepath.Join(t.TempDir(), "doc.pdf")
	if err := os.WriteFile(badFile, []byte("pdf"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, ok := tt.Find("Message composer")
	if !ok {
		t.Fatal("composer rect not found")
	}
	tt.DropFiles(r.Center(), badFile)
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("不支持的文件格式")
	}, "unsupported file warning shown")

	// Send fails -> draft AND attachment preserved.
	cs.Draft.Set("keep draft on failure")
	tt.Frame()
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click send: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("发送失败")
	}, "send failure shown")
	if cs.Draft.Peek() != "keep draft on failure" || len(cs.Attachments.Peek()) != 1 {
		t.Fatalf("draft/attachment lost on send error: %q / %d", cs.Draft.Peek(), len(cs.Attachments.Peek()))
	}

	// Remove attachment via UI button.
	if err := tt.Click("移除附件 clipboard.png"); err != nil {
		t.Fatalf("remove attachment: %v", err)
	}
	tt.Frame()
	if len(cs.Attachments.Peek()) != 0 {
		t.Fatal("expected attachment removed")
	}

	// Waiting-approval reminder strip appears above composer.
	chat.Status.Set(runner.SessionStatus{SessionID: "s1", State: runner.StateAwaitingApproval, PendingApprovals: 2})
	waitFrame(t, tt, time.Second, func() bool {
		return tt.HasText("等待你确认 2 项操作") && tt.HasText("查看下一项")
	}, "waiting approval reminder visible")
	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestComposerColdLaunchControlsEnabledAndDirectSend(t *testing.T) {
	fr := &stubRunner{}
	chat := state.NewChatState(fr, state.ChatStateOptions{})
	models := []config.ModelEntry{
		{ID: "k3.2-flash", Label: "K3.2 Flash", Provider: "kimi-coding"},
		{ID: "MiniMax-M4", Provider: "minimax-cn"},
	}
	cs := state.NewComposerStateWithConfig(fr, chat, config.Config{
		Model:         "k3.2-flash",
		ThinkingLevel: "high",
		Models:        models,
	}, config.NewCatalog(models))

	var createdCwd string
	var createdSel state.ModelSelection
	cs.SetDraftCwd("/work/alpha")
	cs.SetDraftLauncher(&state.DraftSessionLauncher{
		CreateSession: func(_ context.Context, cwd string, sel state.ModelSelection) (*runner.SessionSnapshot, error) {
			createdCwd = cwd
			createdSel = sel
			return &runner.SessionSnapshot{
				SessionID:     "cold-1",
				Cwd:           cwd,
				Model:         sel.ID,
				Provider:      sel.Provider,
				ThinkingLevel: sel.ThinkingLevel,
				Status:        runner.SessionStatus{SessionID: "cold-1", State: runner.StateIdle},
			}, nil
		},
		OnSessionReady: func(snap *runner.SessionSnapshot, _ uint64) {
			chat.ApplySnapshot(snap)
		},
	})

	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ui.OnCleanup(func() {
			cs.Dispose()
			chat.Dispose()
		})
		ViewWithOptions(cs, chat, Options{
			PickDirectory: func(string) (string, error) { return "/work/beta", nil },
		})
	}, 960, 320)
	defer tt.Close()

	// Directory bar is visible in cold-launch draft mode.
	if !tt.HasText("/work/alpha") {
		t.Fatalf("expected draft directory bar, texts=%v", tt.Texts())
	}
	if err := tt.Click("切换目录…"); err != nil {
		t.Fatalf("click switch dir: %v", err)
	}
	waitFrame(t, tt, time.Second, func() bool {
		return cs.DraftCwd.Peek() == "/work/beta" && tt.HasText("/work/beta")
	}, "draft directory updated")

	// Model and thinking selectors are enabled while no session is open.
	if info, ok := tt.AccessNamed("选择模型"); !ok || info.Disabled {
		t.Fatalf("expected model selector enabled on cold launch, ok=%v info=%+v", ok, info)
	}
	if info, ok := tt.AccessNamed("思考等级"); !ok || info.Disabled {
		t.Fatalf("expected thinking selector enabled on cold launch, ok=%v info=%+v", ok, info)
	}

	// Typing enables Send and pressing Enter auto-creates session + sends.
	if err := tt.Focus("Message composer"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("你好")
	tt.Frame()
	if info, ok := tt.AccessNamed("发送"); !ok || info.Disabled {
		t.Fatalf("expected Send enabled after typing on cold launch, ok=%v info=%+v", ok, info)
	}
	tt.Key(0, ui.KeyEnter)

	waitFrame(t, tt, time.Second, func() bool {
		return chat.SessionID.Peek() == "cold-1"
	}, "cold-launch Enter auto-created session")
	if createdCwd != "/work/beta" || createdSel.ID != "k3.2-flash" || createdSel.Provider != "kimi-coding" || createdSel.ThinkingLevel != "high" {
		t.Fatalf("unexpected draft session params: cwd=%q sel=%+v", createdCwd, createdSel)
	}
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if len(fr.sends) != 1 || fr.sends[0].Text != "你好" {
		t.Fatalf("unexpected sends: %+v", fr.sends)
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestComposerBranchEditBannerAndCancel(t *testing.T) {
	fr := &stubRunner{}
	var cs *state.ComposerState
	chat := state.NewChatState(fr, state.ChatStateOptions{
		OnStartBranchEdit: func(target *state.BranchEditTarget) {
			if target != nil {
				cs.EnterBranchEdit(target.OriginalText)
			}
		},
		OnCancelBranchEdit: func(restore bool) {
			cs.ExitBranchEdit(restore)
		},
	})
	defer chat.Dispose()

	cat := config.NewCatalog([]config.ModelEntry{{ID: "gpt-5", Provider: "openai"}})
	cs = state.NewComposerState(fr, chat, cat)
	defer cs.Dispose()

	tt := ui.NewTester(func() {
		View(cs, chat)
	}, 760, 280)

	chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s-be",
		LeafID:    "e-u1",
		Status:    runner.SessionStatus{SessionID: "s-be", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{{ID: "user:e-u1", EntryID: "e-u1", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "orig msg"}}},
		},
	})
	cs.Draft.Set("my draft")
	tt.Frame()

	chat.StartEditFrom(chat.Items.Peek()[0])
	tt.Frame()
	if !tt.HasText("正在从历史节点编辑新分支（原分支保留，原图需按需重新添加）") {
		t.Fatal("expected branch edit banner visible")
	}
	if info, ok := tt.AccessNamed("发送新分支"); !ok || info.Disabled {
		t.Fatalf("expected send button labeled '发送新分支' and enabled, ok=%v info=%+v", ok, info)
	}
	if cs.Draft.Peek() != "orig msg" {
		t.Fatalf("expected draft populated with original message, got %q", cs.Draft.Peek())
	}

	tt.Click("取消编辑")
	tt.Frame()
	if tt.HasText("正在从历史节点编辑新分支（原分支保留，原图需按需重新添加）") {
		t.Fatal("expected branch edit banner dismissed after cancel")
	}
	if cs.Draft.Peek() != "my draft" {
		t.Fatalf("expected draft restored on cancel, got %q", cs.Draft.Peek())
	}
}

func TestComposerImagePickerBoundToOriginatingSession(t *testing.T) {
	fr := &stubRunner{}
	chat := state.NewChatState(fr, state.ChatStateOptions{})
	cs := state.NewComposerState(fr, chat, config.NewCatalog(nil))
	defer cs.Dispose()
	defer chat.Dispose()

	imgPath := filepath.Join(t.TempDir(), "secret-a.png")
	if err := os.WriteFile(imgPath, makePNGBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}

	pickerEntered := make(chan struct{}, 1)
	pickerRelease := make(chan struct{})
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ViewWithOptions(cs, chat, Options{
			PickImages: func() ([]string, error) {
				pickerEntered <- struct{}{}
				<-pickerRelease
				return []string{imgPath}, nil
			},
		})
	}, 960, 320)
	defer tt.Close()

	// Start on Session A and open the native image picker.
	chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: "sess-A", Status: runner.SessionStatus{SessionID: "sess-A", State: runner.StateIdle}})
	cs.OnSessionSwitching("", "sess-A")
	tt.Frame()
	if err := tt.Click("添加图片"); err != nil {
		t.Fatalf("click add image: %v", err)
	}
	<-pickerEntered

	// Switch to Session B while the picker is still open.
	chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: "sess-B", Status: runner.SessionStatus{SessionID: "sess-B", State: runner.StateIdle}})
	cs.OnSessionSwitching("sess-A", "sess-B")
	tt.Frame()

	// Release picker returning secret-a.png -> MUST land on Session A, NOT Session B.
	close(pickerRelease)
	time.Sleep(80 * time.Millisecond)
	tt.Frame()
	if len(cs.Attachments.Peek()) != 0 {
		t.Fatalf("Session A's picked image leaked into active Session B: %+v", cs.Attachments.Peek())
	}

	// Switch back to Session A -> secret-a.png is present there.
	cs.OnSessionSwitching("sess-B", "sess-A")
	waitFrame(t, tt, time.Second, func() bool { return len(cs.Attachments.Peek()) == 1 && cs.Attachments.Peek()[0].Name == "secret-a.png" }, "image attached to originating Session A")
}

func TestTerminalBlockPreview(t *testing.T) {
	r := &stubRunner{}
	chat := state.NewChatState(r, state.ChatStateOptions{})
	c := state.NewComposerState(r, chat, config.NewCatalog(nil))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ui.OnCleanup(chat.Dispose)
		ui.OnCleanup(c.Dispose)
		View(c, chat)
	}, 800, 600)
	defer tt.Close()
	chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: "s"})
	c.OnSessionSwitching("", "s")
	c.AddTerminal("s", "终端 1", "@image:missing")
	tt.Frame()
	if err := tt.Click("展开"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	for _, dark := range []bool{true, false} {
		tt.SetDark(dark)
		for _, zoom := range []float32{1, 1.25, 1.5} {
			tt.SetZoom(zoom)
			tt.Frame()
			if !tt.HasText("@image:missing") {
				t.Fatal(tt.Texts())
			}
		}
	}
	if err := tt.Click("移除"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	if len(c.TerminalBlocks.Peek()) != 0 || !tt.Focused("Message composer") || len(tt.OwnedWrites()) != 0 {
		t.Fatal("remove", tt.Texts(), tt.OwnedWrites())
	}
}

func TestReminderBanner(t *testing.T) {
	fr := &stubRunner{}
	chat := state.NewChatState(fr, state.ChatStateOptions{})
	cs := state.NewComposerState(fr, chat, nil)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ui.OnCleanup(func() { cs.Dispose(); chat.Dispose() })
		View(cs, chat)
	}, 520, 460)
	defer tt.Close()
	st := runner.SessionStatus{State: runner.StateIdle, HasReminders: true}
	chat.Status.Set(st)
	cs.Draft.Set("keep")
	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		for _, zoom := range []float32{1, 1.25, 1.5} {
			tt.SetZoom(zoom)
			tt.Frame()
			if !strings.Contains(strings.Join(tt.Texts(), " "), "会话提醒") || cs.Draft.Peek() != "keep" {
				t.Fatal(tt.Texts())
			}
			if err := tt.Focus("Message composer"); err != nil {
				t.Fatal(err)
			}
		}
	}
	st.ReminderWarning = "提醒已暂停"
	chat.Status.Set(st)
	tt.Frame()
	if !tt.HasText(st.ReminderWarning) {
		t.Fatal(tt.Texts())
	}
	st.HasReminders = false
	chat.Status.Set(st)
	tt.Frame()
	if tt.HasText(st.ReminderWarning) {
		t.Fatal("stale reminder")
	}
}
