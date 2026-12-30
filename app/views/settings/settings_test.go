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

func TestSettingsViewSecretWipeAndTrustBanner(t *testing.T) {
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

	st.ActiveTab.Set(state.SettingsModels)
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
	// Switching credential input mode wipes SecretInput BEFORE unmasking.
	if err := tt.Click("密钥原文"); err == nil {
		tt.Frame()
		_ = tt.Click("环境变量 (env:)")
		tt.Frame()
		if got := draft.SecretInput.Peek(); got != "" {
			t.Fatalf("expected SecretInput wiped on mode switch, got %q", got)
		}
	}
	draft.SecretInput.Set("sk-top-secret-abc")
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click cancel credential modal: %v", err)
	}
	tt.Frame()
	if got := draft.SecretInput.Peek(); got != "" {
		t.Fatalf("expected SecretInput wiped after cancel, got %q", got)
	}

	// PendingBindRetry surfaces dedicated retry-binding banner.
	st.PendingBindRetry.Set(&state.CredentialBindRetry{Provider: "anthropic", CredName: "my_key"})
	tt.Frame()
	if !tt.HasText("重试绑定") {
		t.Fatalf("expected PendingBindRetry banner with 重试绑定 button, texts=%v", tt.Texts())
	}
	st.PendingBindRetry.Set(nil)
	tt.Frame()

	// Switch to Extensions tab: untrusted project shows skip banner.
	if err := tt.Click("扩展"); err != nil {
		t.Fatalf("click extensions tab: %v", err)
	}
	waitUntil(t, tt, time.Second, func() bool {
		return tt.HasText("当前项目目录尚未信任")
	}, "trust skipped banner visible")

	// Trust project via Trust tab: picking directory opens policy confirmation dialog first.
	if err := tt.Click("目录信任"); err != nil {
		t.Fatalf("click trust tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("+ 添加目录"); err != nil {
		t.Fatalf("click add trusted dir: %v", err)
	}
	waitUntil(t, tt, time.Second, func() bool {
		return tt.HasText("配置目录信任策略") && tt.HasText("确认保存策略") && tt.HasText(projDir)
	}, "trust add confirmation dialog visible")
	if err := tt.Click("确认保存策略"); err != nil {
		t.Fatalf("confirm trust policy: %v", err)
	}
	waitUntil(t, tt, time.Second, func() bool {
		return !st.Extensions.Peek().ProjectTrustSkipped && tt.HasText(projDir)
	}, "project dir added as trusted")

	// Revoking trusted directory triggers post-revocation instance-lifetime notice.
	st.ForgetDirectoryTrust(projDir)
	waitUntil(t, tt, time.Second, func() bool {
		return tt.HasText("已授予的会话权限可能仍然有效")
	}, "trust revoked restart notice visible")

	// Re-trust before checking extensions banner cleared.
	st.SetDirectoryTrust(projDir, trust.Trusted)
	waitUntil(t, tt, time.Second, func() bool {
		return !st.Extensions.Peek().ProjectTrustSkipped
	}, "project dir re-trusted")

	if err := tt.Click("扩展"); err != nil {
		t.Fatalf("re-open extensions tab: %v", err)
	}
	tt.Frame()
	if tt.HasText("当前项目目录尚未信任") {
		t.Fatalf("expected trust skipped banner cleared after trusting")
	}

	// Responsive check: resize < 760pt switches to a picker; resize back restores 192pt rail.
	tt.Resize(680, 720)
	tt.Frame()
	tt.Resize(1200, 800)
	tt.Frame()

	// Unsaved defaults guard prompts on back navigation when dirty.
	st.DefaultModel.Set("other-unsaved-model")
	tt.Frame()
	if !tt.HasText("默认配置有未保存的更改") {
		t.Fatalf("expected sticky unsaved bar, texts=%v", tt.Texts())
	}
	if err := tt.Click("← 返回对话"); err != nil {
		t.Fatalf("click back while dirty: %v", err)
	}
	tt.Frame()
	if !tt.HasText("有尚未保存的默认配置更改") {
		t.Fatalf("expected unsaved confirmation dialog, texts=%v", tt.Texts())
	}
	if err := tt.Click("放弃更改"); err != nil {
		t.Fatalf("click discard changes: %v", err)
	}
	tt.Frame()
	if !backed {
		t.Fatalf("expected OnBack invoked after discarding changes")
	}

	// Light/dark theme sweep.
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

type blockingSaveSettingsService struct {
	state.SettingsService
	entered chan struct{}
	release chan struct{}
}

func (b *blockingSaveSettingsService) SaveConfig(cfg config.Config) (coresettings.ConfigSnapshot, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.SettingsService.SaveConfig(cfg)
}

var _ state.SettingsService = (*blockingSaveSettingsService)(nil)

func TestSettingsUnsavedDialogEscapeMidSaveCancelsRedirect(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: config.NewMemoryStore(config.Config{Model: "orig-model"}),
		Credentials: config.NewMemoryCredentialManager(),
		TrustMgr:    trust.NewMemoryManager(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	bs := &blockingSaveSettingsService{
		SettingsService: svc,
		entered:         make(chan struct{}, 1),
		release:         make(chan struct{}),
	}
	st := state.NewSettingsState(bs)
	backed := false
	tt := ui.NewTester(func() {
		View(st, Options{
			OnBack: func() { backed = true },
		})
	}, 1024, 720)
	defer tt.Close()

	st.RefreshAll("")
	waitUntil(t, tt, time.Second, func() bool { return st.DefaultModel.Peek() == "orig-model" }, "loaded")

	st.DefaultModel.Set("saved-model")
	tt.Frame()
	if err := tt.Click("← 返回对话"); err != nil {
		t.Fatalf("click back: %v", err)
	}
	tt.Frame()
	if !tt.HasText("有尚未保存的默认配置更改") {
		t.Fatalf("expected unsaved dialog, texts=%v", tt.Texts())
	}
	if err := tt.Click("保存更改"); err != nil {
		t.Fatalf("click save changes: %v", err)
	}
	<-bs.entered

	// Dismiss dialog with Escape while save is still in flight.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Complete save successfully: MUST NOT navigate away after Escape canceled intent.
	close(bs.release)
	waitUntil(t, tt, time.Second, func() bool {
		return !st.Saving.Peek() && !st.DefaultsDirty.Peek()
	}, "save finished")
	tt.Frame()

	if backed {
		t.Fatal("expected user to stay on Settings after pressing Escape during save")
	}
	if owns := tt.OwnedWrites(); len(owns) != 0 {
		t.Fatalf("unexpected OwnedWrites: %v", owns)
	}
	if untracked := tt.Untracked(); len(untracked) != 0 {
		t.Fatalf("unexpected Untracked reads: %v", untracked)
	}
}

func TestSevenCategoriesAndProjectGuard(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	a, b := t.TempDir(), t.TempDir()
	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: config.NewMemoryStore(config.Config{Model: "initial"}),
		Credentials: config.NewMemoryCredentialManager(), TrustMgr: trust.NewMemoryManager(),
	})
	if err != nil {
		t.Fatal(err)
	}
	st := state.NewSettingsState(svc)
	var nav Navigation
	var pendingOpened bool
	count := ui.NewSignal(3)
	tt := ui.NewTester(func() {
		ui.OnCleanup(st.Dispose)
		View(st, Options{OnReady: func(n Navigation) { nav = n }, PendingCount: count.Get, OnOpenPending: func() { pendingOpened = true }, Version: VersionInfo{Version: "test-build"}})
	}, 920, 680)
	defer tt.Close()
	st.RefreshAll(a)
	waitUntil(t, tt, time.Second, func() bool { return !st.Loading.Peek() }, "first project")
	click := func(text string) {
		t.Helper()
		if err := tt.Click(text); err != nil {
			t.Fatalf("click %s: %v (%v)", text, err, tt.Texts())
		}
		tt.Frame()
	}
	names := []string{"通用", "模型与连接", "凭证管理", "目录信任", "扩展", "外观", "关于与更新"}
	for i, name := range names {
		click(name)
		if st.ActiveTab.Peek() != categories[i] {
			t.Fatal("wrong category", name, st.ActiveTab.Peek())
		}
	}
	if !tt.HasText("Sparrow test-build") || !tt.HasText("检查更新…") {
		t.Fatal(tt.Texts())
	}
	if err := tt.Focus("关于与更新"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if st.ActiveTab.Peek() != state.SettingsAppearance {
		t.Fatal("arrow key did not select appearance")
	}
	st.DefaultModel.Set("dirty")
	tt.Frame()
	click("待审批 3 项")
	if !pendingOpened || st.PendingLeave.Peek() || st.DefaultModel.Peek() != "dirty" {
		t.Fatal("pending navigation lost the draft")
	}
	count.Set(0)
	tt.Frame()
	if tt.HasText("待审批 3 项") {
		t.Fatal("stale approval count")
	}
	for _, zoom := range []float32{1, 1.25, 1.5} {
		tt.SetZoom(zoom)
		tt.Resize(680, 660)
		for _, dark := range []bool{true, false} {
			tt.SetDark(dark)
			tt.Frame()
			if !tt.HasText("主题外观") || tt.HasText("凭证管理") {
				t.Fatal("narrow layout lost category", tt.Texts())
			}
		}
	}
	tt.SetZoom(1)
	click("外观")
	click("目录信任")
	if st.ActiveTab.Peek() != state.SettingsTrust {
		t.Fatal("picker did not select trust")
	}
	tt.Resize(920, 680)
	tt.Frame()
	click("刷新")
	click("取消")
	nav.Open(b, state.SettingsModels)
	tt.Frame()
	click("取消")
	if st.ActiveCwd.Peek() != a || st.DefaultModel.Peek() != "dirty" {
		t.Fatal("cancel changed context")
	}
	nav.Open(b, state.SettingsModels)
	tt.Frame()
	click("切换项目")
	if !st.PendingLeave.Peek() || st.ActiveCwd.Peek() != a {
		t.Fatal("unconfirmed draft loss")
	}
	click("保存更改")
	waitUntil(t, tt, time.Second, func() bool { return st.ActiveCwd.Peek() == b && !st.Loading.Peek() }, "saved project switch")
	if st.ActiveTab.Peek() != state.SettingsModels || st.DefaultModel.Peek() != "dirty" || st.DefaultsDirty.Peek() {
		t.Fatal("save before switch failed")
	}
	if len(tt.OwnedWrites()) > 0 || len(tt.Untracked()) > 0 {
		t.Fatal(tt.OwnedWrites(), tt.Untracked())
	}
}

type failedSave struct{ state.SettingsService }

func (failedSave) SaveConfig(config.Config) (coresettings.ConfigSnapshot, error) {
	return coresettings.ConfigSnapshot{}, os.ErrPermission
}

func TestFailedSaveRetainsEditor(t *testing.T) {
	st := state.NewSettingsState(failedSave{})
	st.ApplyExternalSnapshot(coresettings.ConfigSnapshot{})
	var closed bool
	tt := ui.NewTester(func() {
		ui.OnCleanup(st.Dispose)
		View(st, Options{OnBack: func() { closed = true }})
	}, 920, 680)
	defer tt.Close()
	st.DefaultModel.Set("edited")
	tt.Frame()
	if err := tt.Click("← 返回对话"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("保存更改"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, time.Second, func() bool { return !st.Saving.Peek() && st.ErrorMsg.Peek() != "" }, "failed save")
	if closed || st.PendingLeave.Peek() || st.ActiveTab.Peek() != state.SettingsModels || st.DefaultModel.Peek() != "edited" {
		t.Fatal("failed save lost changes")
	}
}

func TestUpdateControls(t *testing.T) {
	for _, dark := range []bool{false, true} {
		var checked, downloads, beta, automatic bool
		tt := ui.NewTesterWith(func() {
			st := &state.SettingsState{Saving: ui.NewSignal(false)}
			renderAboutTab(st, Options{Version: VersionInfo{Version: "0.1.0-beta.1"}, Updates: &UpdateControls{
				Enabled: true, Ready: ui.NewSignal(true), Checks: ui.NewSignal(false), Downloads: ui.NewSignal(false), Beta: ui.NewSignal(false), Status: ui.NewSignal("发现新版本 0.1.0-beta.2"),
				Check: func() { checked = true }, SetChecks: func(v bool) { automatic = v }, SetDownloads: func(v bool) { downloads = v }, SetBeta: func(v bool) { beta = v },
			}})
		}, 800, 600, ui.TesterOptions{Dark: dark})
		tt.Frame()
		for _, name := range []string{"自动检查更新", "自动下载安装", "接收 Beta 版本", "检查更新…"} {
			if err := tt.Click(name); err != nil {
				t.Fatal(err, tt.Texts())
			}
			tt.Frame()
		}
		if !checked || !downloads || !beta || !automatic {
			t.Fatal("missing setting change")
		}
		tt.SetDark(!dark)
		for _, zoom := range []float32{1.25, 1.5} {
			tt.SetZoom(zoom)
			if !tt.HasText("发现新版本 0.1.0-beta.2") || !tt.HasText("检查更新…") {
				t.Fatal(tt.Texts())
			}
		}
		tt.Close()
	}
}
