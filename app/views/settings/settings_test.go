package settings

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/state"
	coresettings "github.com/sparrow-agent/sparrow/core/settings"
)

func waitUntil(t *testing.T, tt *ui.Tester, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s (texts=%v)", desc, tt.Texts())
}

func TestSettingsViewFourTabsSecretWipeAndTrustBanner(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("SPARROW_HOME", homeDir)
	projDir := t.TempDir()
	skDir := filepath.Join(projDir, ".sparrow", "skills", "local-sk")
	if err := os.MkdirAll(skDir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\nname: local-sk\ndescription: Local skill\n---\n# Local\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	store := config.NewMemoryStore(config.Config{
		Model:         "claude-sonnet-4",
		Provider:      "anthropic",
		APIKey:        "sk-inline-do-not-display",
		ThinkingLevel: "medium",
		Models: []config.ModelEntry{
			{ID: "claude-sonnet-4", Provider: "anthropic", Label: "Sonnet 4", Badge: "preset"},
		},
	})
	creds := config.NewMemoryCredentialManager()
	trustMgr := trust.NewMemoryManager()
	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: store,
		Credentials: creds,
		TrustMgr:    trustMgr,
		ProbeFunc: func(_ context.Context, path string) (config.PluginDetail, error) {
			return config.PluginDetail{PluginSummary: config.PluginSummary{Path: path}}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	st := state.NewSettingsState(svc)
	backed := false
	tt := ui.NewTester(func() {
		View(st, Options{
			OnBack: func() { backed = true },
			PickDirectory: func(string) (string, error) {
				return projDir, nil
			},
		})
	}, 1200, 800)
	defer tt.Close()

	st.RefreshAll(projDir)
	waitUntil(t, tt, time.Second, func() bool {
		return !st.Loading.Peek() && tt.HasText("模型目录 ([[models]])")
	}, "models tab loaded")

	// Switch to Credentials tab, open modal, type secret, cancel -> wiped.
	if err := tt.Click("凭证管理"); err != nil {
		t.Fatalf("click credentials tab: %v", err)
	}
	waitUntil(t, tt, time.Second, func() bool {
		return tt.HasText("Provider 就绪状态") && tt.HasText("移除内联 api_key")
	}, "credentials tab rendered with inline warning")

	if err := tt.Click("+ 添加命名凭证"); err != nil {
		t.Fatalf("open add credential modal: %v", err)
	}
	tt.Frame()
	draft := st.CredModal.Peek()
	if draft == nil {
		t.Fatalf("expected CredModal open")
	}
	draft.Name.Set("test_cred")
	draft.SecretInput.Set("sk-top-secret-abc")
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click cancel credential modal: %v", err)
	}
	tt.Frame()
	if got := draft.SecretInput.Peek(); got != "" {
		t.Fatalf("expected SecretInput wiped after cancel, got %q", got)
	}

	// Switch to Extensions tab: untrusted project shows skip banner.
	if err := tt.Click("扩展"); err != nil {
		t.Fatalf("click extensions tab: %v", err)
	}
	waitUntil(t, tt, time.Second, func() bool {
		return tt.HasText("当前项目目录尚未信任")
	}, "trust skipped banner visible")

	// Trust project via Trust tab -> banner clears.
	if err := tt.Click("目录信任"); err != nil {
		t.Fatalf("click trust tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("+ 添加目录"); err != nil {
		t.Fatalf("click add trusted dir: %v", err)
	}
	waitUntil(t, tt, time.Second, func() bool {
		return !st.Extensions.Peek().ProjectTrustSkipped && tt.HasText(projDir)
	}, "project dir added as trusted")

	if err := tt.Click("扩展"); err != nil {
		t.Fatalf("re-open extensions tab: %v", err)
	}
	tt.Frame()
	if tt.HasText("当前项目目录尚未信任") {
		t.Fatalf("expected trust skipped banner cleared after trusting")
	}

	// Light/dark theme sweep.
	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		tt.Frame()
	}

	// Back button callback.
	if err := tt.Click("← 返回对话"); err != nil {
		t.Fatalf("click back: %v", err)
	}
	if !backed {
		t.Fatalf("expected OnBack invoked")
	}

	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}
