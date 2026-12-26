package state

import (
	"context"
	"os"
	"path/filepath"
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
}
