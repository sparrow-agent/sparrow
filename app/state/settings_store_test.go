package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/runner"
	coresettings "github.com/sparrow-agent/sparrow/core/settings"
)

func newTestSettingsService(t *testing.T, initial config.Config, projDir string) (*coresettings.Service, *config.Store, *config.CredentialManager, *trust.Manager) {
	t.Helper()
	homeDir := t.TempDir()
	t.Setenv("SPARROW_HOME", homeDir)
	store := config.NewMemoryStore(initial)
	creds := config.NewMemoryCredentialManager()
	trustMgr := trust.NewMemoryManager()

	pluginsDir := filepath.Join(homeDir, "plugins")
	if err := os.MkdirAll(pluginsDir, 0o755); err != nil {
		t.Fatalf("mkdir plugins: %v", err)
	}
	pluginPath := filepath.Join(pluginsDir, "demo-plugin")
	if err := os.WriteFile(pluginPath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatalf("write plugin: %v", err)
	}

	if projDir != "" {
		skDir := filepath.Join(projDir, ".sparrow", "skills", "proj-skill")
		if err := os.MkdirAll(skDir, 0o755); err != nil {
			t.Fatalf("mkdir skill: %v", err)
		}
		if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\nname: proj-skill\ndescription: Project skill\n---\n# Body\nHello\n"), 0o644); err != nil {
			t.Fatalf("write skill: %v", err)
		}
	}

	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: store,
		Credentials: creds,
		TrustMgr:    trustMgr,
		PluginsDir:  pluginsDir,
		ProbeFunc: func(_ context.Context, path string) (config.PluginDetail, error) {
			return config.PluginDetail{
				PluginSummary: config.PluginSummary{Name: "demo-plugin", Path: path, Executable: true, Enabled: true},
				ManifestName:  "Demo Plugin",
				Version:       "0.1.0",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, store, creds, trustMgr
}

func TestSettingsStateCredentialWipeAndExtensions(t *testing.T) {
	projDir := t.TempDir()
	svc, _, creds, _ := newTestSettingsService(t, config.Config{APIKey: "sk-inline-secret"}, projDir)
	st := NewSettingsState(svc)

	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	st.RefreshAll(projDir)
	waitFor(t, tt, time.Second, func() bool {
		return !st.Loading.Peek() && st.CredOverview.Peek().HasInlineAPIKey
	}, "initial RefreshAll loaded")

	// Cancel path must wipe SecretInput immediately.
	st.OpenAddCredentialDialog("openai_key", false)
	draft := st.CredModal.Peek()
	draft.SecretInput.Set("sk-should-be-wiped-cancel")
	st.CloseCredentialModal()
	if got := draft.SecretInput.Peek(); got != "" {
		t.Fatalf("expected SecretInput wiped on cancel, got %q", got)
	}

	// Submit path must wipe SecretInput immediately and persist credential.
	st.OpenAddCredentialDialog("openai_key", false)
	draft2 := st.CredModal.Peek()
	draft2.SecretInput.Set("sk-should-be-wiped-save")
	st.SaveCredential()
	if got := draft2.SecretInput.Peek(); got != "" {
		t.Fatalf("expected SecretInput wiped immediately on save, got %q", got)
	}
	waitFor(t, tt, time.Second, func() bool {
		return !st.Saving.Peek() && st.CredModal.Peek() == nil
	}, "SaveCredential finished")
	if status := creds.Status("openai_key"); !status.Configured || status.Source != config.SourceFile {
		t.Fatalf("expected saved credential in manager, got %+v", status)
	}

	// Untrusted directory reports skipped project scan; trusting clears it.
	if !st.Extensions.Peek().ProjectTrustSkipped {
		t.Fatalf("expected ProjectTrustSkipped=true for untrusted dir")
	}
	st.SetDirectoryTrust(projDir, trust.Trusted)
	waitFor(t, tt, time.Second, func() bool {
		return !st.Extensions.Peek().ProjectTrustSkipped && len(st.TrustedDirs.Peek()) == 1
	}, "trust updated and extensions rescanned")

	// Toggle plugin disabled and back.
	plugins := st.Extensions.Peek().Plugins
	if len(plugins) != 1 || !plugins[0].Enabled {
		t.Fatalf("expected 1 enabled plugin, got %+v", plugins)
	}
	st.SetPluginEnabled(plugins[0], false)
	waitFor(t, tt, time.Second, func() bool {
		ps := st.Extensions.Peek().Plugins
		return len(ps) == 1 && !ps[0].Enabled
	}, "plugin disabled")
}

func TestAppStoreHotReloadUpdatesComposerWithoutInterruptingSession(t *testing.T) {
	initial := config.Config{
		Model:    "model-a",
		Provider: "openai",
		Models: []config.ModelEntry{
			{ID: "model-a", Provider: "openai", Label: "Model A"},
		},
	}
	svc, _, _, _ := newTestSettingsService(t, initial, "")
	fr := &draftFirstRunner{}
	app := NewAppStoreWithSettings(fr, &fakeSidebarProjects{}, initial, svc.Catalog(), svc)

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
		ui.OnCleanup(app.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Cold-launch draft mode: adding & selecting a new default updates Composer immediately.
	if _, err := svc.UpsertModel(config.ModelEntry{ID: "model-b", Provider: "openai", Label: "Model B"}); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	waitFor(t, tt, time.Second, func() bool {
		for _, m := range app.Composer.AvailableModels.Peek() {
			if m.ID == "model-b" {
				return true
			}
		}
		return false
	}, "Composer AvailableModels hot-reloaded with model-b")

	if _, err := svc.SetDefaultModel("model-b", "openai"); err != nil {
		t.Fatalf("SetDefaultModel: %v", err)
	}
	waitFor(t, tt, time.Second, func() bool {
		return app.Composer.SelectedModel.Peek() == "Model B"
	}, "cold-launch SelectedModel followed new default Model B")

	// Open an active session on model-a; changing global default must NOT switch it.
	app.Chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s-active",
		Model:     "model-a",
		Provider:  "openai",
		Status:    runner.SessionStatus{SessionID: "s-active", State: runner.StateIdle, Model: "model-a", Provider: "openai"},
	})
	if _, err := svc.UpsertModel(config.ModelEntry{ID: "model-c", Provider: "openai", Label: "Model C"}); err != nil {
		t.Fatalf("UpsertModel model-c: %v", err)
	}
	if _, err := svc.SetDefaultModel("model-c", "openai"); err != nil {
		t.Fatalf("SetDefaultModel model-c: %v", err)
	}
	waitFor(t, tt, time.Second, func() bool {
		for _, m := range app.Composer.AvailableModels.Peek() {
			if m.ID == "model-c" {
				return true
			}
		}
		return false
	}, "AvailableModels includes model-c")
	if got := app.Composer.SelectedModel.Peek(); got != "Model A" {
		t.Fatalf("active session model must stay Model A, got %q", got)
	}

	// Out-of-order lower revision must NOT regress Composer or SettingsState.
	app.handleSettingsChange(coresettings.ChangeEvent{
		Snapshot: coresettings.ConfigSnapshot{
			Revision: 1,
			Config: config.Config{
				Model:    "stale-model",
				Provider: "openai",
				Models:   []config.ModelEntry{{ID: "stale-model", Provider: "openai", Label: "Stale"}},
			},
			Catalog: config.NewCatalog([]config.ModelEntry{{ID: "stale-model", Provider: "openai", Label: "Stale"}}),
		},
	})
	tt.Frame()
	if app.Composer.AvailableModels.Peek()[0].ID == "stale-model" {
		t.Fatalf("out-of-order lower revision regressed Composer.AvailableModels")
	}
}

type hookSettingsService struct {
	SettingsService
	listExtFn  func(activeCwd string) (coresettings.ExtensionsSnapshot, error)
	setTrustFn func(dir string, dec trust.Decision) error
	forgetFn   func(dir string) error
	discoverFn func(ctx context.Context, req config.DiscoverRequest) ([]config.ModelEntry, error)
}

func (h *hookSettingsService) ListExtensions(cwd string) (coresettings.ExtensionsSnapshot, error) {
	if h.listExtFn != nil {
		return h.listExtFn(cwd)
	}
	return h.SettingsService.ListExtensions(cwd)
}

func (h *hookSettingsService) SetDirectoryTrust(dir string, dec trust.Decision) error {
	if h.setTrustFn != nil {
		return h.setTrustFn(dir, dec)
	}
	return h.SettingsService.SetDirectoryTrust(dir, dec)
}

func (h *hookSettingsService) ForgetDirectoryTrust(dir string) error {
	if h.forgetFn != nil {
		return h.forgetFn(dir)
	}
	return h.SettingsService.ForgetDirectoryTrust(dir)
}

func (h *hookSettingsService) DiscoverModels(ctx context.Context, req config.DiscoverRequest) ([]config.ModelEntry, error) {
	if h.discoverFn != nil {
		return h.discoverFn(ctx, req)
	}
	return h.SettingsService.DiscoverModels(ctx, req)
}

func TestRefreshAllStaleSnapshotDoesNotOverwriteSave(t *testing.T) {
	svc, _, _, _ := newTestSettingsService(t, config.Config{
		Model:         "model-a",
		Provider:      "openai",
		ThinkingLevel: "low",
		Models:        []config.ModelEntry{{ID: "model-a", Provider: "openai", Label: "Model A"}},
	}, "")

	extEntered := make(chan struct{})
	releaseExt := make(chan struct{})
	var blockOnce bool
	wrapped := &hookSettingsService{
		SettingsService: svc,
		listExtFn: func(cwd string) (coresettings.ExtensionsSnapshot, error) {
			if !blockOnce {
				blockOnce = true
				close(extEntered)
				<-releaseExt
			}
			return svc.ListExtensions(cwd)
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()
	initial, err := svc.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.ApplyExternalSnapshot(initial)

	st.RefreshAll("")
	<-extEntered

	// User saves B while RefreshAll is blocked after loading A.
	st.DefaultModel.Set("model-b")
	st.DefaultThinking.Set("high")
	st.SaveDefaults()
	waitFor(t, tt, time.Second, func() bool {
		return !st.Saving.Peek() && st.ConfigSnap.Peek().Config.Model == "model-b"
	}, "save model-b applied")

	// Release slow RefreshAll; it must clear Loading but NOT revert model-b to model-a.
	close(releaseExt)
	waitFor(t, tt, time.Second, func() bool {
		return !st.Loading.Peek()
	}, "RefreshAll finished")
	if got := st.DefaultModel.Peek(); got != "model-b" {
		t.Fatalf("stale RefreshAll reverted DefaultModel to %q, want model-b", got)
	}
	if got := st.DefaultThinking.Peek(); got != "high" {
		t.Fatalf("stale RefreshAll reverted DefaultThinking to %q, want high", got)
	}
}

func TestTrustRevocationSerializedNeverOverwritten(t *testing.T) {
	projDir := t.TempDir()
	svc, _, _, trustMgr := newTestSettingsService(t, config.Config{}, projDir)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var callIdx int
	wrapped := &hookSettingsService{
		SettingsService: svc,
		setTrustFn: func(dir string, dec trust.Decision) error {
			callIdx++
			if callIdx == 1 {
				close(firstEntered)
				<-releaseFirst
			}
			return svc.SetDirectoryTrust(dir, dec)
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Grant trust (blocks inside first write), then immediately revoke trust.
	st.SetDirectoryTrust(projDir, trust.Trusted)
	<-firstEntered
	st.SetDirectoryTrust(projDir, trust.Untrusted)
	close(releaseFirst)

	waitFor(t, tt, time.Second, func() bool {
		return !st.TrustPending.Peek()[projDir] && len(st.TrustedDirs.Peek()) == 1
	}, "serialized trust queue drained")
	if trustMgr.IsTrusted(projDir) {
		t.Fatalf("expected directory to end up untrusted after rapid revoke")
	}
	if st.TrustedDirs.Peek()[0].Decision != trust.Untrusted {
		t.Fatalf("expected UI TrustedDirs decision Untrusted, got %v", st.TrustedDirs.Peek()[0].Decision)
	}
}

func TestDiscoverLateCallbackDoesNotClobberNewRequest(t *testing.T) {
	svc, _, _, _ := newTestSettingsService(t, config.Config{}, "")

	aEntered := make(chan struct{})
	releaseA := make(chan struct{})
	bEntered := make(chan struct{})
	releaseB := make(chan struct{})
	var reqIdx int
	wrapped := &hookSettingsService{
		SettingsService: svc,
		discoverFn: func(ctx context.Context, req config.DiscoverRequest) ([]config.ModelEntry, error) {
			reqIdx++
			if reqIdx == 1 {
				close(aEntered)
				<-releaseA
				return []config.ModelEntry{{ID: "stale-from-A", Provider: "openrouter"}}, nil
			}
			close(bEntered)
			<-releaseB
			return []config.ModelEntry{{ID: "fresh-from-B", Provider: "ollama"}}, nil
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	st.OpenDiscoverDialog()
	st.RunDiscoverModels()
	<-aEntered

	st.CloseDiscoverDialog()
	st.OpenDiscoverDialog()
	st.RunDiscoverModels()
	<-bEntered

	// Release A while B is still in flight.
	close(releaseA)
	time.Sleep(30 * time.Millisecond)
	tt.Frame()
	if !st.Discovering.Peek() {
		t.Fatalf("late callback from A cleared Discovering while B is still active")
	}
	if len(st.Discovered.Peek()) != 0 {
		t.Fatalf("late callback from A polluted Discovered: %+v", st.Discovered.Peek())
	}

	close(releaseB)
	waitFor(t, tt, time.Second, func() bool {
		return !st.Discovering.Peek() && len(st.Discovered.Peek()) == 1
	}, "discovery B completed")
	if got := st.Discovered.Peek()[0].ID; got != "fresh-from-B" {
		t.Fatalf("expected fresh-from-B, got %q", got)
	}
}

func TestModelDraftPreservesTagsOnEdit(t *testing.T) {
	initial := config.Config{
		Models: []config.ModelEntry{
			{
				ID:       "qwen-vl",
				Provider: "ollama",
				Label:    "Qwen VL",
				Tags:     []string{"vision", "local"},
			},
		},
	}
	svc, store, _, _ := newTestSettingsService(t, initial, "")
	st := NewSettingsState(svc)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	// Save unchanged round-trip.
	st.OpenEditModelDialog(initial.Models[0])
	st.SaveModelDraft()
	waitFor(t, tt, time.Second, func() bool { return st.EditingModel.Peek() == nil && !st.Saving.Peek() }, "unchanged save done")

	loaded, _ := store.Load()
	if got := loaded.Config.Models[0].Tags; len(got) != 2 || got[0] != "vision" || got[1] != "local" {
		t.Fatalf("tags lost on unchanged save: %v", got)
	}

	// Edit only Label and save again.
	st.OpenEditModelDialog(loaded.Config.Models[0])
	st.EditingModel.Peek().Label.Set("Qwen VL Renamed")
	st.SaveModelDraft()
	waitFor(t, tt, time.Second, func() bool { return st.EditingModel.Peek() == nil && !st.Saving.Peek() }, "label rename save done")

	loaded2, _ := store.Load()
	if loaded2.Config.Models[0].Label != "Qwen VL Renamed" {
		t.Fatalf("expected label updated, got %q", loaded2.Config.Models[0].Label)
	}
	if got := loaded2.Config.Models[0].Tags; len(got) != 2 || got[0] != "vision" || got[1] != "local" {
		t.Fatalf("tags lost on label rename save: %v", got)
	}
}

func TestSettingsStateBindProviderCredential(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	svc, _, creds, _ := newTestSettingsService(t, config.Config{}, "")
	st := NewSettingsState(svc)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	st.OpenBindProviderCredentialDialog("openai")
	draft := st.CredModal.Peek()
	draft.SecretInput.Set("sk-bound-secret-5678")
	st.SaveCredential()
	if draft.SecretInput.Peek() != "" {
		t.Fatalf("expected SecretInput wiped immediately")
	}
	waitFor(t, tt, time.Second, func() bool {
		return !st.Saving.Peek() && st.CredModal.Peek() == nil
	}, "bind credential save done")

	var found bool
	for _, p := range st.CredOverview.Peek().Providers {
		if p.Provider == "openai" {
			found = true
			if !p.Configured || p.Source != config.SourceFile {
				t.Fatalf("expected openai Configured=true from file, got %+v", p)
			}
		}
	}
	if !found {
		t.Fatalf("openai not found in CredOverview.Providers")
	}
	if got, _, err := creds.Resolve(context.Background(), "openai"); err != nil || got != "sk-bound-secret-5678" {
		t.Fatalf("Resolve bound credential failed: got=%q err=%v", got, err)
	}
}

type saveHookSettingsService struct {
	hookSettingsService
	saveCfgFn func(cfg config.Config) (coresettings.ConfigSnapshot, error)
}

func (s *saveHookSettingsService) SaveConfig(cfg config.Config) (coresettings.ConfigSnapshot, error) {
	if s.saveCfgFn != nil {
		return s.saveCfgFn(cfg)
	}
	return s.SettingsService.SaveConfig(cfg)
}

func TestDirectSaveStaleRevisionDoesNotOverwriteNewerBroadcast(t *testing.T) {
	svc, _, _, _ := newTestSettingsService(t, config.Config{Model: "init", Provider: "openai"}, "")
	saveEntered := make(chan struct{})
	releaseSave := make(chan struct{})

	wrapped := &saveHookSettingsService{
		hookSettingsService: hookSettingsService{SettingsService: svc},
		saveCfgFn: func(cfg config.Config) (coresettings.ConfigSnapshot, error) {
			close(saveEntered)
			<-releaseSave
			return coresettings.ConfigSnapshot{
				Revision: 1,
				Config:   config.Config{Model: "model-rev1", Provider: "openai"},
			}, nil
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()
	initial, err := svc.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.ApplyExternalSnapshot(initial)

	st.DefaultModel.Set("model-rev1")
	st.SaveDefaults()
	<-saveEntered

	// External broadcast with rev 2 arrives first.
	st.ApplyExternalSnapshot(coresettings.ConfigSnapshot{
		Revision: 2,
		Config:   config.Config{Model: "model-rev2", Provider: "openai"},
	})
	if st.DefaultModel.Peek() != "model-rev2" {
		t.Fatalf("expected DefaultModel=model-rev2, got %q", st.DefaultModel.Peek())
	}

	// Late direct save returning rev 1 must NOT overwrite rev 2.
	close(releaseSave)
	waitFor(t, tt, time.Second, func() bool {
		return !st.Saving.Peek()
	}, "stale save finished")
	if got := st.DefaultModel.Peek(); got != "model-rev2" {
		t.Fatalf("stale rev 1 direct save overwrote rev 2: got %q", got)
	}
}

func TestRefreshAllCrossCwdStaleScanDoesNotOverwrite(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	svc, _, _, trustMgr := newTestSettingsService(t, config.Config{}, dirA)
	if err := trustMgr.SetDecision(dirA, trust.Trusted); err != nil {
		t.Fatal(err)
	}

	aEntered := make(chan struct{})
	releaseA := make(chan struct{})
	wrapped := &hookSettingsService{
		SettingsService: svc,
		listExtFn: func(cwd string) (coresettings.ExtensionsSnapshot, error) {
			if cwd == dirA {
				close(aEntered)
				<-releaseA
			}
			return svc.ListExtensions(cwd)
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	st.RefreshAll(dirA)
	<-aEntered

	// Switch to untrusted dirB and let it finish first.
	st.RefreshAll(dirB)
	waitFor(t, tt, time.Second, func() bool {
		return !st.Loading.Peek() && st.Extensions.Peek().ActiveCwd == dirB && st.Extensions.Peek().ProjectTrustSkipped
	}, "dirB refresh finished")

	// Release slow dirA scan; must be completely discarded.
	close(releaseA)
	time.Sleep(30 * time.Millisecond)
	tt.Frame()
	if st.ActiveCwd.Peek() != dirB {
		t.Fatalf("expected ActiveCwd=%q, got %q", dirB, st.ActiveCwd.Peek())
	}
	if st.Extensions.Peek().ActiveCwd != dirB || !st.Extensions.Peek().ProjectTrustSkipped {
		t.Fatalf("stale dirA extensions overwrote dirB: %+v", st.Extensions.Peek())
	}
}

func TestSettingsDiscoverClearCancelsLateResponse(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: config.NewMemoryStore(config.Config{}),
		Credentials: config.NewMemoryCredentialManager(),
		TrustMgr:    trust.NewMemoryManager(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	aEntered := make(chan struct{})
	releaseA := make(chan struct{})
	wrapped := &hookSettingsService{
		SettingsService: svc,
		discoverFn: func(ctx context.Context, req config.DiscoverRequest) ([]config.ModelEntry, error) {
			if req.BaseURL == "https://a.example/v1" {
				close(aEntered)
				<-releaseA
				return []config.ModelEntry{{ID: "model-from-A", Provider: "a"}}, nil
			}
			return []config.ModelEntry{{ID: "model-from-B", Provider: "b"}}, nil
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	st.DiscoverProvider.Set("a")
	st.DiscoverBaseURL.Set("https://a.example/v1")
	st.RunDiscoverModels()
	<-aEntered

	// User changes endpoint to B and clears results while A is still in flight.
	st.DiscoverProvider.Set("b")
	st.DiscoverBaseURL.Set("https://b.example/v1")
	st.ClearDiscoveredResults()
	if st.Discovering.Peek() {
		t.Fatal("expected Discovering reset when clearing stale request")
	}

	// Release slow A response: must NOT repopulate Discovered under B.
	close(releaseA)
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	if len(st.Discovered.Peek()) != 0 {
		t.Fatalf("late response from A polluted B: %+v", st.Discovered.Peek())
	}
}

func TestSettingsTrustRevokedNoticeWaitsForPersistence(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	projDir := t.TempDir()
	trustMgr := trust.NewMemoryManager()
	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: config.NewMemoryStore(config.Config{}),
		Credentials: config.NewMemoryCredentialManager(),
		TrustMgr:    trustMgr,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.SetDirectoryTrust(projDir, trust.Trusted); err != nil {
		t.Fatalf("seed trust: %v", err)
	}

	failForget := true
	wrapped := &hookSettingsService{
		SettingsService: svc,
		forgetFn: func(dir string) error {
			if failForget {
				return errors.New("disk read-only")
			}
			return svc.ForgetDirectoryTrust(dir)
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	st.RefreshAll(projDir)
	waitFor(t, tt, time.Second, func() bool { return len(st.TrustedDirs.Peek()) == 1 }, "initial trust loaded")

	// Failed forget must NOT announce revocation.
	st.ForgetDirectoryTrust(projDir)
	if st.TrustRevokedNotice.Peek() != "" {
		t.Fatal("TrustRevokedNotice must not appear before persistence succeeds")
	}
	waitFor(t, tt, time.Second, func() bool { return st.ErrorMsg.Peek() != "" }, "forget failure error shown")
	if st.TrustRevokedNotice.Peek() != "" {
		t.Fatal("TrustRevokedNotice must remain empty after failed forget")
	}

	// Succeeding forget shows notice with explicit directory path.
	failForget = false
	st.ForgetDirectoryTrust(projDir)
	waitFor(t, tt, time.Second, func() bool { return strings.Contains(st.TrustRevokedNotice.Peek(), projDir) }, "revoked notice shown after success")

	// Re-trusting clears notice for that directory.
	st.SetDirectoryTrust(projDir, trust.Trusted)
	waitFor(t, tt, time.Second, func() bool { return st.TrustRevokedNotice.Peek() == "" }, "notice cleared after re-trusting")
}

func TestSettingsSaveDefaultsWithDoneReportsFailure(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	svc, err := coresettings.NewService(coresettings.Options{
		ConfigStore: config.NewMemoryStore(config.Config{Model: "orig-model"}),
		Credentials: config.NewMemoryCredentialManager(),
		TrustMgr:    trust.NewMemoryManager(),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	wrapped := &saveHookSettingsService{
		hookSettingsService: hookSettingsService{SettingsService: svc},
		saveCfgFn: func(config.Config) (coresettings.ConfigSnapshot, error) {
			return coresettings.ConfigSnapshot{}, errors.New("write denied")
		},
	}

	st := NewSettingsState(wrapped)
	tt := ui.NewTester(func() {
		st.Bind(ui.Current())
		ui.OnCleanup(st.Dispose)
	}, 600, 400)
	defer tt.Close()

	st.RefreshAll("")
	waitFor(t, tt, time.Second, func() bool { return st.DefaultModel.Peek() == "orig-model" }, "initial model loaded")

	st.DefaultModel.Set("edited-model")
	var gotOK *bool
	st.SaveDefaultsWithDone(func(ok bool) {
		gotOK = &ok
	})
	waitFor(t, tt, time.Second, func() bool { return gotOK != nil }, "save callback fired")
	if *gotOK {
		t.Fatal("expected SaveDefaultsWithDone(false) on error")
	}
	if st.DefaultModel.Peek() != "edited-model" || !st.DefaultsDirty.Peek() {
		t.Fatalf("expected dirty draft preserved on save failure, got %q", st.DefaultModel.Peek())
	}
}

func TestDefaultDraftKeepsNewCredentialBinding(t *testing.T) {
	svc, store, _, _ := newTestSettingsService(t, config.Config{Provider: "openai", Credential: "old", ThinkingLevel: "low"}, "")
	st := NewSettingsState(svc)
	tt := ui.NewTester(func() { st.Bind(ui.Current()); ui.OnCleanup(st.Dispose) }, 600, 400)
	defer tt.Close()
	st.RefreshAll("")
	waitFor(t, tt, time.Second, func() bool { return st.DefaultsReady.Peek() }, "defaults")
	st.DefaultThinking.Set("high")
	st.OpenBindProviderCredentialDialog("openai")
	draft := st.CredModal.Peek()
	draft.Name.Set("new")
	draft.SecretInput.Set("test-only")
	st.SaveCredential()
	waitFor(t, tt, time.Second, func() bool { return !st.Saving.Peek() }, "credential binding")
	if st.DefaultCredential.Peek() != "new" || st.DefaultThinking.Peek() != "high" {
		t.Fatal("binding overwrote edited field or left stale credential")
	}
	st.SaveDefaults()
	waitFor(t, tt, time.Second, func() bool { return !st.Saving.Peek() }, "save edited thinking")
	got, err := store.Load()
	if err != nil || got.Config.Credential != "new" || got.Config.ThinkingLevel != "high" {
		t.Fatal("save reverted new credential or thinking", err)
	}
}

type delayedConfig struct {
	SettingsService
	entered, release chan struct{}
}

func (s delayedConfig) Load() (coresettings.ConfigSnapshot, error) {
	close(s.entered)
	<-s.release
	return s.SettingsService.Load()
}

func TestDefaultsWaitForInitialBaseline(t *testing.T) {
	cfg := config.Config{Provider: "openai", Credential: "persisted", BaseURL: "https://example.test", Model: "existing", Protocol: "openai"}
	svc, store, _, _ := newTestSettingsService(t, cfg, "")
	delayed := delayedConfig{svc, make(chan struct{}), make(chan struct{})}
	st := NewSettingsState(delayed)
	tt := ui.NewTester(func() { st.Bind(ui.Current()); ui.OnCleanup(st.Dispose) }, 600, 400)
	defer tt.Close()
	st.RefreshAll("")
	<-delayed.entered
	st.DefaultThinking.Set("high")
	rejected := false
	st.SaveDefaultsWithDone(func(ok bool) { rejected = !ok })
	close(delayed.release)
	if !rejected || st.Saving.Peek() {
		t.Fatal("saved without reading connection settings")
	}
	waitFor(t, tt, time.Second, func() bool { return st.DefaultsReady.Peek() }, "initial config")
	st.SaveDefaults()
	waitFor(t, tt, time.Second, func() bool { return !st.Saving.Peek() }, "merged defaults")
	got, err := store.Load()
	cfg.ThinkingLevel = "high"
	if err != nil || savedDefaults(got.Config) != savedDefaults(cfg) {
		t.Fatal("initial edits lost existing connection settings", err)
	}
}

func TestDefaultFieldConflictRequiresChoice(t *testing.T) {
	for _, keep := range []bool{false, true} {
		svc, store, _, _ := newTestSettingsService(t, config.Config{Provider: "openai", Credential: "old"}, "")
		st := NewSettingsState(svc)
		tt := ui.NewTester(func() { st.Bind(ui.Current()); ui.OnCleanup(st.Dispose) }, 600, 400)
		defer tt.Close()
		st.RefreshAll("")
		waitFor(t, tt, time.Second, func() bool { return st.DefaultsReady.Peek() }, "initial config")
		st.DefaultCredential.Set("draft")
		st.DefaultThinking.Set("high")
		snap, _, err := svc.BindProviderCredential("openai", "bound")
		if err != nil {
			t.Fatal(err)
		}
		st.ApplyExternalSnapshot(snap)
		st.SaveDefaults()
		if st.Saving.Peek() || st.ConflictNames() != "凭证引用" {
			t.Fatal("conflicting credential could be overwritten")
		}
		st.ResolveDefaultsConflict(keep)
		st.SaveDefaults()
		waitFor(t, tt, time.Second, func() bool { return !st.Saving.Peek() }, "save resolved defaults")
		got, err := store.Load()
		want := "bound"
		if keep {
			want = "draft"
		}
		if err != nil || got.Config.Credential != want || got.Config.ThinkingLevel != "high" {
			t.Fatal("failed to apply field choice", err)
		}
	}
}

type delayedTrust struct {
	SettingsService
	entered, release, done chan struct{}
}

func (s delayedTrust) ListTrustedDirs() []trust.Entry {
	dirs := s.SettingsService.ListTrustedDirs()
	select {
	case <-s.entered:
	default:
		close(s.entered)
		<-s.release
		close(s.done)
	}
	return dirs
}

func TestOlderTrustReadCannotRevertApproval(t *testing.T) {
	svc, _, _, mgr := newTestSettingsService(t, config.Config{}, "")
	delayed := delayedTrust{svc, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	st := NewSettingsState(delayed)
	tt := ui.NewTester(func() { st.Bind(ui.Current()); ui.OnCleanup(st.Dispose) }, 600, 400)
	defer tt.Close()
	st.RefreshTrust()
	<-delayed.entered
	if err := mgr.SetDecision(t.TempDir(), trust.Trusted); err != nil {
		t.Fatal(err)
	}
	st.RefreshTrust()
	waitFor(t, tt, time.Second, func() bool { return len(st.TrustedDirs.Peek()) == 1 }, "newer trust read")
	close(delayed.release)
	<-delayed.done
	for range 4 {
		tt.Frame()
		time.Sleep(time.Millisecond)
	}
	if len(st.TrustedDirs.Peek()) != 1 {
		t.Fatal("older read reverted approval")
	}
}
