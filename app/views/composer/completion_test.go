package composer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
)

func TestCompletionAndLocalCommands(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "中文 文件.go"), []byte("not sent"), 0600); err != nil {
		t.Fatal(err)
	}
	fr := &stubRunner{}
	chat := state.NewChatState(fr, state.ChatStateOptions{})
	cs := state.NewComposerState(fr, chat, config.NewCatalog([]config.ModelEntry{{ID: "demo"}}))
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ui.OnCleanup(func() { cs.Dispose(); chat.Dispose() })
		View(cs, chat)
	}, 800, 600)
	defer tt.Close()
	chat.ApplySnapshot(&runner.SessionSnapshot{SessionID: "s1", Cwd: cwd, Status: runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}})
	cs.OnSessionSwitching("", "s1")
	tt.Frame()
	if err := tt.Focus("Message composer"); err != nil {
		t.Fatal(err)
	}
	tt.Type("/")
	waitFrame(t, tt, 2*time.Second, func() bool { return tt.HasText("/help") }, "slash menu")
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyUp)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if cs.Draft.Peek() != "/help " || cs.CommandDialog.Peek() != nil {
		t.Fatalf("Return must only complete: %q", cs.Draft.Peek())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !tt.HasText("输入帮助") {
		t.Fatalf("missing help dialog: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if err := tt.Focus("Message composer"); err != nil {
		t.Fatal(err)
	}
	tt.Type("查看 @中")
	waitFrame(t, tt, 2*time.Second, func() bool { return tt.HasText("@中文 文件.go") }, "path result")
	tt.SetDark(true)
	tt.SetZoom(1.25)
	tt.Frame()
	tt.SetZoom(1.5)
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if cs.Draft.Peek() != "查看 @\"中文 文件.go\" " {
		t.Fatalf("bad path completion %q", cs.Draft.Peek())
	}
	cs.Draft.Set("")
	tt.Frame()
	tt.Type("/th")
	waitFrame(t, tt, 2*time.Second, func() bool { return tt.HasText("/think") }, "think menu")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("/think") || cs.Draft.Peek() != "/th" {
		t.Fatal("Esc must dismiss without clearing text")
	}
	cs.Draft.Set("/model")
	cs.SubmitSend()
	tt.Frame()
	if cs.CommandDialog.Peek() == nil {
		t.Fatal("missing model picker")
	}
	cs.ChooseCommandOption("demo")
	waitFrame(t, tt, time.Second, func() bool { return cs.Draft.Peek() == "" }, "model applied")
	cs.Draft.Set("/think high")
	cs.SubmitSend()
	waitFrame(t, tt, time.Second, func() bool { return cs.Draft.Peek() == "" }, "think applied")
	cs.Draft.Set("/compact")
	cs.SubmitSend()
	waitFrame(t, tt, time.Second, func() bool { return cs.Draft.Peek() == "" }, "compact applied")
	chat.Status.Set(runner.SessionStatus{SessionID: "s1", State: runner.StateRunning})
	cs.Draft.Set("/compact")
	cs.SubmitFollowUp()
	cs.SubmitSteer()
	if cs.ErrorMsg.Peek() == "" || cs.Draft.Peek() != "/compact" {
		t.Fatal("queued local action lost draft")
	}
	tt.Frame()
	if writes := tt.OwnedWrites(); len(writes) > 0 {
		t.Fatalf("owned writes: %v", writes)
	}
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if len(fr.sends)+len(fr.followUps)+len(fr.steers) != 0 || len(fr.compacts) != 1 || len(fr.setModelCalls) != 1 || fr.setModelCalls[0] != "demo" || len(fr.setThinkCalls) != 1 || fr.setThinkCalls[0] != "high" {
		t.Fatalf("unexpected dispatch %+v", fr)
	}
}

func TestCompletionFollowsActiveWindowAndDraftDir(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for dir, name := range map[string]string{a: "aaa.go", b: "abb.go"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	fr := &stubRunner{}
	chat := state.NewChatState(fr, state.ChatStateOptions{})
	cs := state.NewComposerState(fr, chat, nil)
	tt := ui.NewTester(func() {
		chat.Bind(ui.Current())
		ui.OnCleanup(func() { cs.Dispose(); chat.Dispose() })
		View(cs, chat)
	}, 640, 480)
	defer tt.Close()
	cs.SetWindowProject(a)
	if cs.CompletionDir() != "" {
		t.Fatal("scanning unconfirmed cwd")
	}
	cs.SetDraftCwd(a)
	if err := tt.Focus("Message composer"); err != nil {
		t.Fatal(err)
	}
	tt.Type("@a")
	tt.Frame()
	cs.SetDraftCwd(b)
	tt.Frame()
	waitFrame(t, tt, 2*time.Second, func() bool { return tt.HasText("@abb.go") }, "changed project")
	if tt.HasText("@aaa.go") {
		t.Fatal("stale project result")
	}
	tt.SetWindowActive(false)
	tt.Frame()
	tt.Frame()
	if tt.HasText("@abb.go") {
		t.Fatal("inactive menu remained open")
	}
	tt.SetWindowActive(true)
	waitFrame(t, tt, 2*time.Second, func() bool { return tt.HasText("@abb.go") }, "active project")
	if err := tt.Click("@abb.go 文件"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if cs.Draft.Peek() != "@abb.go " || !tt.Focused("Message composer") {
		t.Fatalf("mouse completion failed: %q %v", cs.Draft.Peek(), tt.Texts())
	}
	if len(tt.Untracked()) != 0 {
		t.Fatalf("untracked reads: %v", tt.Untracked())
	}
}
