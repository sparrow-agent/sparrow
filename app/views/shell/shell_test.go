package shell

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/app/views/sidebar"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	coresettings "github.com/sparrow-agent/sparrow/core/settings"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

type stubAppRunner struct {
	openSnap *runner.SessionSnapshot
}

func (r stubAppRunner) CreateSession(_ context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{
		SessionID: "s1",
		Cwd:       opts.Cwd,
		Model:     opts.Model,
		Provider:  opts.Provider,
		Status:    runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
	}, nil
}
func (r stubAppRunner) OpenSession(context.Context, string, runner.OpenOptions) (*runner.SessionSnapshot, error) {
	if r.openSnap != nil {
		return r.openSnap, nil
	}
	return nil, runner.ErrSessionNotOpen
}
func (r stubAppRunner) Snapshot(string) (*runner.SessionSnapshot, error) {
	if r.openSnap != nil {
		return r.openSnap, nil
	}
	return nil, runner.ErrSessionNotOpen
}
func (stubAppRunner) ReloadSession(context.Context, string) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}
func (stubAppRunner) SwitchBranch(context.Context, string, string, bool) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}
func (stubAppRunner) EditFromEntry(context.Context, string, string, runner.SendRequest, bool) error {
	return nil
}
func (stubAppRunner) ForkSession(_ context.Context, sid, _ string, opts session.ForkOptions) (*session.Summary, error) {
	return &session.Summary{ID: "forked-" + sid, Cwd: opts.Cwd, Title: opts.Title}, nil
}
func (stubAppRunner) ExportSessionToFile(context.Context, string, string, session.ExportOptions) error {
	return nil
}
func (stubAppRunner) ResolveApproval(string, string, agent.ApprovalDecision) error { return nil }
func (stubAppRunner) Subscribe(string, func(runner.SessionEvent)) func()           { return func() {} }
func (r stubAppRunner) SubscribeSnapshot(string, func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	if r.openSnap != nil {
		return r.openSnap, func() {}, nil
	}
	return nil, nil, runner.ErrSessionNotOpen
}
func (stubAppRunner) SetPinnedSession(string)                                    {}
func (stubAppRunner) DeleteSession(context.Context, string) error                { return nil }
func (stubAppRunner) SubscribeGlobal(func(runner.GlobalEvent)) func()            { return func() {} }
func (stubAppRunner) ActiveStatuses() map[string]runner.SessionStatus            { return nil }
func (stubAppRunner) Send(context.Context, string, runner.SendRequest) error     { return nil }
func (stubAppRunner) Steer(context.Context, string, runner.SendRequest) error    { return nil }
func (stubAppRunner) FollowUp(context.Context, string, runner.SendRequest) error { return nil }
func (stubAppRunner) Abort(string) error                                         { return nil }
func (stubAppRunner) SetModel(context.Context, string, string, ...agent.SetModelOption) error {
	return nil
}
func (stubAppRunner) SetThinkingLevel(context.Context, string, string) error { return nil }
func (stubAppRunner) Compact(context.Context, string, string) (*agent.CompactionResult, error) {
	return &agent.CompactionResult{}, nil
}

type stubProjects struct{}

func (stubProjects) List(context.Context) ([]projects.ProjectView, error) {
	return []projects.ProjectView{
		{
			Cwd:    "/work/demo",
			Name:   "demo",
			Exists: true,
			Sessions: []session.Summary{
				{ID: "s1", Title: "Hello Sparrow", Model: "claude-sonnet-4"},
			},
		},
	}, nil
}
func (stubProjects) RegisterProject(string) error { return nil }
func (stubProjects) ForkToNewCwd(string, string, string) (*session.Summary, error) {
	return &session.Summary{ID: "fork-1"}, nil
}

func waitShell(t *testing.T, tt *ui.Tester, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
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

func TestShellViewNewSessionHeroDiagnosticsAndAppearance(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	envRes := shellenv.ProbeResult{
		Shell:      "/bin/zsh",
		Applied:    true,
		PATHBefore: "/usr/bin:/bin",
		PATHAfter:  "/opt/homebrew/bin:/usr/bin:/bin",
	}
	cfgStore := config.NewMemoryStore(config.Config{
		Model:    "claude-sonnet-4",
		Provider: "anthropic",
		Models: []config.ModelEntry{
			{ID: "claude-sonnet-4", Label: "Sonnet 4", Provider: "anthropic"},
		},
	})
	settingsSvc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: cfgStore,
		Credentials: config.NewMemoryCredentialManager(),
		TrustMgr:    trust.NewMemoryManager(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var pickedTheme theme.Mode
	tt := ui.NewTester(viewWithOptions(nil, stubAppRunner{}, stubProjects{}, config.Config{}, settingsSvc.Catalog(), settingsSvc, envRes, sidebar.Options{
		ApplyTheme: func(m theme.Mode, sig *ui.Signal[theme.Mode]) {
			pickedTheme = m
			sig.Set(m)
		},
	}), 1440, 900)
	defer tt.Close()

	waitShell(t, tt, func() bool {
		return tt.HasText("Hello Sparrow") && tt.HasText("今天想做什么？") && tt.HasText("梳理项目结构")
	}, "new session hero and sidebar loaded")

	// Clicking a starter suggestion fills the composer and hides the cards.
	if err := tt.Click("梳理项目结构"); err != nil {
		t.Fatalf("click starter card: %v", err)
	}
	tt.Frame()
	if tt.HasText("检查最近改动") {
		t.Fatal("expected starter cards hidden once draft is non-empty")
	}

	// Open Settings -> verify Appearance tab & Diagnostics modal bridge.
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("click settings: %v", err)
	}
	waitShell(t, tt, func() bool {
		return tt.HasText("模型与 Provider") && tt.HasText("外观") && tt.HasText("环境诊断")
	}, "settings pane with appearance and diagnostics")

	if err := tt.Click("外观"); err != nil {
		t.Fatalf("click appearance tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("深色"); err != nil {
		t.Fatalf("click dark theme: %v", err)
	}
	if pickedTheme != theme.ModeDark {
		t.Fatalf("expected ModeDark, got %v", pickedTheme)
	}

	if err := tt.Click("环境诊断"); err != nil {
		t.Fatalf("open diagnostics modal: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Login Shell PATH Probe (core/shellenv)") {
		t.Fatalf("expected diagnostics section in modal, texts=%v", tt.Texts())
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("close diagnostics modal: %v", err)
	}
	tt.Frame()

	// Return to chat view cleanly.
	if err := tt.Click("← 返回对话"); err != nil {
		t.Fatalf("click back to chat: %v", err)
	}
	tt.Frame()
	if !tt.HasText("今天想做什么？") {
		t.Fatalf("expected new session hero restored, texts=%v", tt.Texts())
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

func TestShellResponsiveInspectorAndNarrowOverlays(t *testing.T) {
	envRes := shellenv.ProbeResult{Shell: "/bin/zsh", Applied: true}
	catalog := config.NewCatalog([]config.ModelEntry{
		{ID: "claude-sonnet-4", Label: "Sonnet 4", Provider: "anthropic"},
	})
	runnerStub := stubAppRunner{
		openSnap: &runner.SessionSnapshot{
			SessionID:     "s1",
			Title:         "Hello Sparrow",
			Cwd:           "/work/demo",
			Model:         "claude-sonnet-4",
			Provider:      "anthropic",
			ThinkingLevel: "medium",
			Status:        runner.SessionStatus{SessionID: "s1", State: runner.StateIdle},
		},
	}

	tt := ui.NewTester(viewWithOptions(nil, runnerStub, stubProjects{}, config.Config{}, catalog, nil, envRes, sidebar.Options{}), 1440, 900)
	defer tt.Close()

	waitShell(t, tt, func() bool { return tt.HasText("Hello Sparrow") }, "sidebar loaded")

	// Open session s1 so inspector button is available.
	if err := tt.Click("Hello Sparrow"); err != nil {
		t.Fatalf("open session: %v", err)
	}
	waitShell(t, tt, func() bool { return tt.HasText("开始对话") }, "session opened")

	// Open docked inspector at 1440×900.
	if err := tt.Click("会话详情"); err != nil {
		t.Fatalf("open inspector: %v", err)
	}
	waitShell(t, tt, func() bool { return tt.HasText("工作目录") && tt.HasText("压缩上下文") }, "inspector docked")

	// Resize to 1280×800 (still docked: 1280 - 256 - 296 = 728 >= 648).
	tt.Resize(1280, 800)
	tt.Frame()
	if !tt.HasText("工作目录") {
		t.Fatal("expected inspector visible at 1280×800")
	}

	// Resize to 1024×700 (inspector no longer docked: 1024 - 256 - 296 = 472 < 648).
	tt.Resize(1024, 700)
	tt.Frame()
	if tt.HasText("压缩上下文") {
		t.Fatal("expected inspector auto-collapsed from docked mode at 1024×700")
	}
	// Clicking inspector opens it as an overlay.
	if err := tt.Click("会话详情"); err != nil {
		t.Fatalf("open inspector overlay: %v", err)
	}
	tt.Frame()
	if !tt.HasText("压缩上下文") {
		t.Fatal("expected inspector overlay opened at 1024×700")
	}
	// Closing overlay returns cleanly.
	if err := tt.Click("关闭详情"); err != nil {
		t.Fatalf("close inspector overlay: %v", err)
	}
	tt.Frame()

	// Resize to 800×600 (sidebar auto-collapses: 800 - 256 = 544 < 648).
	tt.Resize(800, 600)
	tt.Frame()
	// Global search modal (Cmd+K) MUST work even when sidebar is hidden/unmounted.
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if !tt.HasText("范围：项目名、目录路径、会话标题、服务商、模型与标识（不含消息正文）") {
		t.Fatalf("expected root-mounted search modal reachable at 800×600 with hidden sidebar, texts=%v", tt.Texts())
	}
	if err := tt.Click("关闭搜索"); err != nil {
		t.Fatalf("close search modal at 800×600: %v", err)
	}
	tt.Frame()

	if err := tt.Click("显示侧栏"); err != nil {
		t.Fatalf("open sidebar overlay at 800x600: %v", err)
	}
	tt.Frame()
	if !tt.HasText("最近会话") {
		t.Fatal("expected sidebar overlay visible at 800×600")
	}

	// Widening back to 1440×900 restores user preferences cleanly.
	tt.Resize(1440, 900)
	tt.Frame()
	if !tt.HasText("工作目录") || !tt.HasText("Hello Sparrow") {
		t.Fatal("expected docked sidebar and inspector restored at 1440×900")
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}
