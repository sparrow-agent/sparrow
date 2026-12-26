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

type stubAppRunner struct{}

func (stubAppRunner) CreateSession(context.Context, runner.CreateOptions) (*runner.SessionSnapshot, error) {
	return &runner.SessionSnapshot{SessionID: "s1", Status: runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}}, nil
}
func (stubAppRunner) OpenSession(context.Context, string, runner.OpenOptions) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}
func (stubAppRunner) Snapshot(string) (*runner.SessionSnapshot, error) {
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
func (stubAppRunner) SubscribeSnapshot(string, func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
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

func TestShellViewIntegrationDiagnosticsAndTheme(t *testing.T) {
	envRes := shellenv.ProbeResult{
		Shell:      "/bin/zsh",
		Applied:    true,
		PATHBefore: "/usr/bin:/bin",
		PATHAfter:  "/opt/homebrew/bin:/usr/bin:/bin",
	}
	catalog := config.NewCatalog([]config.ModelEntry{
		{ID: "claude-sonnet-4", Label: "Sonnet 4", Provider: "anthropic"},
	})

	tt := ui.NewTester(viewWithOptions(nil, stubAppRunner{}, stubProjects{}, config.Config{}, catalog, nil, envRes, sidebar.Options{
		ApplyTheme: func(_ theme.Mode, sig *ui.Signal[theme.Mode]) { sig.Set(theme.ModeDark) },
	}), 1280, 800)
	defer tt.Close()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("Hello Sparrow") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !tt.HasText("Hello Sparrow") {
		t.Fatalf("expected session rendered in shell sidebar, texts=%v", tt.Texts())
	}

	// Open and close diagnostics modal.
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

func TestShellViewSwitchChatSettingsLossless(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	envRes := shellenv.ProbeResult{Shell: "/bin/zsh", Applied: true}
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

	tt := ui.NewTester(viewWithOptions(nil, stubAppRunner{}, stubProjects{}, config.Config{}, settingsSvc.Catalog(), settingsSvc, envRes, sidebar.Options{
		ApplyTheme: func(_ theme.Mode, sig *ui.Signal[theme.Mode]) { sig.Set(theme.ModeLight) },
	}), 1280, 800)
	defer tt.Close()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("Hello Sparrow") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Open settings pane.
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("click settings: %v", err)
	}
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("模型与 Provider") && tt.HasText("模型目录 ([[models]])") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !tt.HasText("模型目录 ([[models]])") {
		t.Fatalf("expected settings view visible, texts=%v", tt.Texts())
	}

	// Return to chat pane and verify conversation view is still alive.
	if err := tt.Click("← 返回对话"); err != nil {
		t.Fatalf("click back to chat: %v", err)
	}
	tt.Frame()
	if !tt.HasText("开始新对话") && !tt.HasText("开始对话") {
		t.Fatalf("expected chat view restored, texts=%v", tt.Texts())
	}

	// Open settings again and verify round-trip works cleanly.
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("re-open settings: %v", err)
	}
	tt.Frame()
	if !tt.HasText("凭证管理") {
		t.Fatalf("expected settings view on second open, texts=%v", tt.Texts())
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}
