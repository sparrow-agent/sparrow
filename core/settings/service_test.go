package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
)

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }

func TestSaveAndModelEditsPreserveAPIKeyAndUneditedFields(t *testing.T) {
	initial := config.Config{
		Model:           "claude-sonnet-4",
		Provider:        "anthropic",
		APIKey:          "sk-secret-inline-1234567890",
		ThinkingLevel:   "medium",
		Prompts:         []string{"/extra/prompts"},
		DisabledPlugins: []string{"legacy-plugin"},
		AllowedTools:    []string{"read", "bash"},
		DisallowedTools: []string{"rm"},
		Memory: config.MemorySettings{
			Enabled:           boolPtr(false),
			ReconcileOnSearch: boolPtr(true),
			SearchScoreFloor:  floatPtr(0.35),
			CCIndex:           true,
		},
		Checkpoint: config.CheckpointSettings{
			Thresholds: []string{"50%", "80%"},
			PushCaps:   map[string]int{"bash": 3},
		},
		Compaction: config.CompactionSettings{
			MaxContext: config.StringVal("180K"),
		},
		Dream: config.DreamSettings{
			Enabled:        boolPtr(true),
			IntervalDays:   7,
			RecentSessions: 10,
		},
		Models: []config.ModelEntry{
			{ID: "claude-sonnet-4", Provider: "anthropic", Label: "Sonnet 4"},
		},
	}

	store := config.NewMemoryStore(initial)
	svc, err := NewService(Options{ConfigStore: store})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var events atomic.Int32
	unsub := svc.Subscribe(func(ev ChangeEvent) {
		events.Add(1)
		if ev.Snapshot.Config.APIKey != "" {
			t.Errorf("broadcast leaked plaintext APIKey")
		}
		if !ev.Snapshot.HasInlineAPIKey {
			t.Errorf("expected HasInlineAPIKey=true during preserve test")
		}
	})
	defer unsub()

	loaded, err := svc.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Config.APIKey != "" {
		t.Fatalf("Load leaked plaintext APIKey: %q", loaded.Config.APIKey)
	}
	if !loaded.HasInlineAPIKey {
		t.Fatalf("expected HasInlineAPIKey=true")
	}

	// Save top-level defaults using sanitized config copy.
	edited := loaded.Config
	edited.ThinkingLevel = "high"
	edited.BaseURL = "https://example.invalid/v1"
	edited.Protocol = "openai"
	saved, err := svc.SaveConfig(edited)
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if saved.Config.APIKey != "" || !saved.HasInlineAPIKey {
		t.Fatalf("expected sanitized config with HasInlineAPIKey=true, got key=%q has=%v", saved.Config.APIKey, saved.HasInlineAPIKey)
	}

	// Upsert, Replace (rename ID), and Delete a model.
	if _, err := svc.UpsertModel(config.ModelEntry{ID: "gpt-5", Provider: "openai", Label: "GPT-5"}); err != nil {
		t.Fatalf("UpsertModel: %v", err)
	}
	if _, err := svc.ReplaceModel("openai", "gpt-5", config.ModelEntry{ID: "gpt-5-mini", Provider: "openai", Label: "GPT-5 Mini"}); err != nil {
		t.Fatalf("ReplaceModel: %v", err)
	}
	if _, err := svc.DeleteModel("openai", "gpt-5-mini"); err != nil {
		t.Fatalf("DeleteModel: %v", err)
	}

	raw, err := store.Load()
	if err != nil {
		t.Fatalf("raw store.Load: %v", err)
	}
	if raw.Config.APIKey != initial.APIKey {
		t.Fatalf("APIKey was clobbered: got %q, want %q", raw.Config.APIKey, initial.APIKey)
	}
	if raw.Config.Memory.Enabled == nil || *raw.Config.Memory.Enabled != false ||
		raw.Config.Memory.ReconcileOnSearch == nil || !*raw.Config.Memory.ReconcileOnSearch ||
		raw.Config.Memory.SearchScoreFloor == nil || *raw.Config.Memory.SearchScoreFloor != 0.35 ||
		!raw.Config.Memory.CCIndex {
		t.Fatalf("Memory settings lost: %+v", raw.Config.Memory)
	}
	if len(raw.Config.Checkpoint.Thresholds) != 2 || raw.Config.Checkpoint.Thresholds[0] != "50%" ||
		raw.Config.Checkpoint.PushCaps["bash"] != 3 {
		t.Fatalf("Checkpoint thresholds lost: %+v", raw.Config.Checkpoint)
	}
	if raw.Config.Compaction.MaxContext.String() != "180K" {
		t.Fatalf("Compaction settings lost: %+v", raw.Config.Compaction)
	}
	if raw.Config.Dream.Enabled == nil || !*raw.Config.Dream.Enabled ||
		raw.Config.Dream.IntervalDays != 7 || raw.Config.Dream.RecentSessions != 10 {
		t.Fatalf("Dream settings lost: %+v", raw.Config.Dream)
	}
	if len(raw.Config.Prompts) != 1 || raw.Config.Prompts[0] != "/extra/prompts" {
		t.Fatalf("Prompts lost: %+v", raw.Config.Prompts)
	}
	if len(raw.Config.DisabledPlugins) != 1 || raw.Config.DisabledPlugins[0] != "legacy-plugin" {
		t.Fatalf("DisabledPlugins lost: %+v", raw.Config.DisabledPlugins)
	}
	if len(raw.Config.AllowedTools) != 2 || len(raw.Config.DisallowedTools) != 1 {
		t.Fatalf("Tool lists lost: allowed=%v disallowed=%v", raw.Config.AllowedTools, raw.Config.DisallowedTools)
	}
	if events.Load() != 4 {
		t.Fatalf("expected 4 change events, got %d", events.Load())
	}
}

func TestClearInlineAPIKeyAndValidationRejection(t *testing.T) {
	store := config.NewMemoryStore(config.Config{
		Model:         "claude-sonnet-4",
		Provider:      "anthropic",
		APIKey:        "sk-inline-secret",
		ThinkingLevel: "low",
		Models: []config.ModelEntry{
			{ID: "claude-sonnet-4", Provider: "anthropic"},
		},
	})
	svc, err := NewService(Options{ConfigStore: store})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var events atomic.Int32
	var lastHasInline atomic.Bool
	lastHasInline.Store(true)
	svc.Subscribe(func(ev ChangeEvent) {
		events.Add(1)
		lastHasInline.Store(ev.Snapshot.HasInlineAPIKey)
	})

	// Invalid thinking level must be rejected with diagnostics and no broadcast.
	badSnap, err := svc.SaveConfig(config.Config{
		Model:         "claude-sonnet-4",
		Provider:      "anthropic",
		ThinkingLevel: "ultra-invalid-level",
	})
	if err == nil {
		t.Fatalf("expected validation error for invalid thinking level")
	}
	if len(badSnap.Diagnostics) == 0 {
		t.Fatalf("expected validation diagnostics on rejected save")
	}
	if events.Load() != 0 {
		t.Fatalf("rejected save must not broadcast, got %d events", events.Load())
	}

	// Clearing inline api_key broadcasts HasInlineAPIKey=false.
	cleared, err := svc.ClearInlineAPIKey()
	if err != nil {
		t.Fatalf("ClearInlineAPIKey: %v", err)
	}
	if cleared.HasInlineAPIKey || lastHasInline.Load() {
		t.Fatalf("expected HasInlineAPIKey=false after ClearInlineAPIKey")
	}
	if events.Load() != 1 {
		t.Fatalf("expected 1 broadcast, got %d", events.Load())
	}

	// Deleting current default model emits a warning diagnostic.
	delSnap, err := svc.DeleteModel("anthropic", "claude-sonnet-4")
	if err != nil {
		t.Fatalf("DeleteModel: %v", err)
	}
	hasWarn := false
	for _, d := range delSnap.Diagnostics {
		if d.Severity == config.SeverityWarning && d.Field == "model" {
			hasWarn = true
		}
	}
	if !hasWarn {
		t.Fatalf("expected default-model deletion warning, got diagnostics=%+v", delSnap.Diagnostics)
	}
}

func TestDiscoverAndImportModels(t *testing.T) {
	store := config.NewMemoryStore(config.Config{})
	svc, err := NewService(Options{
		ConfigStore: store,
		DiscoverFunc: func(_ context.Context, req config.DiscoverRequest, _ *config.CredentialManager) ([]config.ModelEntry, error) {
			return []config.ModelEntry{
				{ID: "llama3.3", Provider: req.Provider, Label: "Llama 3.3", Badge: "local"},
				{ID: "qwen2.5-coder", Provider: req.Provider, Label: "Qwen Coder", Badge: "local"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	found, err := svc.DiscoverModels(context.Background(), config.DiscoverRequest{
		Provider: "ollama",
		BaseURL:  "http://localhost:11434/v1",
		Protocol: "openai",
	})
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("expected 2 discovered models, got %d", len(found))
	}
	if _, ok := svc.Catalog().Lookup("ollama", "llama3.3"); !ok {
		t.Fatalf("expected discovered model merged into catalog")
	}

	snap, err := svc.ImportDiscoveredModels(found)
	if err != nil {
		t.Fatalf("ImportDiscoveredModels: %v", err)
	}
	if len(snap.Config.Models) != 2 {
		t.Fatalf("expected 2 persisted models, got %d", len(snap.Config.Models))
	}
}

func TestCredentialOverviewRedactedAndNeverExecutesCommands(t *testing.T) {
	tmp := t.TempDir()
	marker := filepath.Join(tmp, "cmd-executed")

	store := config.NewMemoryStore(config.Config{APIKey: "sk-inline-never-show"})
	creds := config.NewMemoryCredentialManager()
	svc, err := NewService(Options{
		ConfigStore: store,
		Credentials: creds,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	if err := creds.Set("openai_key", "sk-super-secret-value-9999"); err != nil {
		t.Fatalf("creds.Set literal: %v", err)
	}
	if err := creds.Set("cmd_key", `!sh -c "touch `+marker+`"`); err != nil {
		t.Fatalf("creds.Set command: %v", err)
	}

	ov, err := svc.CredentialOverview()
	if err != nil {
		t.Fatalf("CredentialOverview: %v", err)
	}
	if !ov.HasInlineAPIKey {
		t.Fatalf("expected HasInlineAPIKey=true")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("CredentialOverview MUST NOT execute !command credential (marker stat err=%v)", err)
	}

	sawLiteral := false
	sawCommand := false
	for _, st := range ov.Named {
		if st.MaskedKey == "sk-super-secret-value-9999" {
			t.Fatalf("plaintext secret leaked in MaskedKey")
		}
		if st.Name == "openai_key" {
			sawLiteral = true
			if st.Source != config.SourceFile || !st.Configured {
				t.Fatalf("unexpected openai_key status: %+v", st)
			}
		}
		if st.Name == "cmd_key" {
			sawCommand = true
			if st.Source != config.SourceCommand || !st.Configured {
				t.Fatalf("unexpected cmd_key status: %+v", st)
			}
		}
	}
	if !sawLiteral || !sawCommand {
		t.Fatalf("missing expected named credentials: literal=%v command=%v named=%+v", sawLiteral, sawCommand, ov.Named)
	}

	if err := svc.SetCredential("custom_tok", "env:MY_CUSTOM_TOKEN"); err != nil {
		t.Fatalf("SetCredential: %v", err)
	}
	if err := svc.DeleteCredential("custom_tok"); err != nil {
		t.Fatalf("DeleteCredential: %v", err)
	}
}

func TestTrustCRUDAndExtensionsTrustGate(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("SPARROW_HOME", homeDir)

	projDir := t.TempDir()
	skillDir := filepath.Join(projDir, ".sparrow", "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	skillContent := "---\nname: demo-skill\ndescription: A project demo skill\n---\n# Demo Skill Body\nHello!\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillContent), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	promptDir := filepath.Join(projDir, ".sparrow", "prompts")
	if err := os.MkdirAll(promptDir, 0o755); err != nil {
		t.Fatalf("mkdir prompts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(promptDir, "demo-tpl.md"), []byte("Run tests for $1"), 0o644); err != nil {
		t.Fatalf("write template: %v", err)
	}

	pluginsDir := filepath.Join(homeDir, "plugins")
	if err := os.MkdirAll(pluginsDir, 0o755); err != nil {
		t.Fatalf("mkdir plugins: %v", err)
	}
	pluginPath := filepath.Join(pluginsDir, "my-plugin")
	if err := os.WriteFile(pluginPath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatalf("write plugin: %v", err)
	}

	trustMgr := trust.NewMemoryManager()
	store := config.NewMemoryStore(config.Config{})
	probeErr := errors.New("probe timed out")
	svc, err := NewService(Options{
		ConfigStore: store,
		TrustMgr:    trustMgr,
		PluginsDir:  pluginsDir,
		ProbeFunc: func(ctx context.Context, path string) (config.PluginDetail, error) {
			if ctx.Err() != nil {
				return config.PluginDetail{}, ctx.Err()
			}
			if path == "fail-me" {
				return config.PluginDetail{}, probeErr
			}
			return config.PluginDetail{
				PluginSummary: config.PluginSummary{Name: "my-plugin", Path: path},
				ManifestName:  "My Plugin",
				Version:       "1.2.3",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Untrusted directory must skip project-local skills and templates.
	extUntrusted, err := svc.ListExtensions(projDir)
	if err != nil {
		t.Fatalf("ListExtensions untrusted: %v", err)
	}
	if !extUntrusted.ProjectTrustSkipped {
		t.Fatalf("expected ProjectTrustSkipped=true for untrusted project")
	}
	for _, sk := range extUntrusted.Skills {
		if sk.Name == "demo-skill" {
			t.Fatalf("untrusted project skill MUST NOT be scanned")
		}
	}
	for _, tp := range extUntrusted.Templates {
		if tp.Name == "demo-tpl" {
			t.Fatalf("untrusted project template MUST NOT be scanned")
		}
	}

	// Trust CRUD sorting check.
	dirZ := filepath.Join(homeDir, "z-dir")
	dirA := filepath.Join(homeDir, "a-dir")
	if err := svc.SetDirectoryTrust(dirZ, trust.Untrusted); err != nil {
		t.Fatalf("SetDirectoryTrust dirZ: %v", err)
	}
	if err := svc.SetDirectoryTrust(dirA, trust.Undecided); err != nil {
		t.Fatalf("SetDirectoryTrust dirA: %v", err)
	}
	if err := svc.SetDirectoryTrust(projDir, trust.Trusted); err != nil {
		t.Fatalf("SetDirectoryTrust projDir: %v", err)
	}
	dirs := svc.ListTrustedDirs()
	if len(dirs) != 3 || dirs[0].Path > dirs[1].Path || dirs[1].Path > dirs[2].Path {
		t.Fatalf("expected sorted trust entries, got %+v", dirs)
	}
	if err := svc.ForgetDirectoryTrust(dirZ); err != nil {
		t.Fatalf("ForgetDirectoryTrust: %v", err)
	}

	// Trusted directory scans project skills and templates and supports lazy loading.
	extTrusted, err := svc.ListExtensions(projDir)
	if err != nil {
		t.Fatalf("ListExtensions trusted: %v", err)
	}
	if extTrusted.ProjectTrustSkipped {
		t.Fatalf("expected ProjectTrustSkipped=false after trusting directory")
	}
	var skillPath, tplPath string
	for _, sk := range extTrusted.Skills {
		if sk.Name == "demo-skill" {
			skillPath = sk.Path
		}
	}
	for _, tp := range extTrusted.Templates {
		if tp.Name == "demo-tpl" {
			tplPath = tp.Path
		}
	}
	if skillPath == "" || tplPath == "" {
		t.Fatalf("expected project skill & template discovered, skills=%+v templates=%+v", extTrusted.Skills, extTrusted.Templates)
	}
	detail, err := svc.LoadSkillDetail(skillPath)
	if err != nil || detail.Body == "" {
		t.Fatalf("LoadSkillDetail: err=%v body=%q", err, detail.Body)
	}
	body, err := svc.LoadTemplateBody(tplPath)
	if err != nil || body != "Run tests for $1" {
		t.Fatalf("LoadTemplateBody: err=%v body=%q", err, body)
	}

	// Plugin enable/disable toggles Config.DisabledPlugins cleanly.
	if len(extTrusted.Plugins) != 1 || !extTrusted.Plugins[0].Enabled {
		t.Fatalf("expected 1 enabled plugin, got %+v", extTrusted.Plugins)
	}
	if _, err := svc.SetPluginEnabled("my-plugin", false); err != nil {
		t.Fatalf("SetPluginEnabled false: %v", err)
	}
	extDisabled, err := svc.ListExtensions(projDir)
	if err != nil {
		t.Fatalf("ListExtensions after disable: %v", err)
	}
	if len(extDisabled.Plugins) != 1 || extDisabled.Plugins[0].Enabled {
		t.Fatalf("expected plugin disabled, got %+v", extDisabled.Plugins)
	}
	if _, err := svc.SetPluginEnabled(pluginPath, true); err != nil {
		t.Fatalf("SetPluginEnabled true by path: %v", err)
	}
	extReenabled, err := svc.ListExtensions(projDir)
	if err != nil {
		t.Fatalf("ListExtensions after enable: %v", err)
	}
	if len(extReenabled.Plugins) != 1 || !extReenabled.Plugins[0].Enabled {
		t.Fatalf("expected plugin re-enabled, got %+v", extReenabled.Plugins)
	}

	// ProbePlugin propagates mock result and error/timeout.
	pDetail, err := svc.ProbePlugin(context.Background(), pluginPath)
	if err != nil || pDetail.ManifestName != "My Plugin" {
		t.Fatalf("ProbePlugin ok: err=%v detail=%+v", err, pDetail)
	}
	if _, err := svc.ProbePlugin(context.Background(), "fail-me"); !errors.Is(err, probeErr) {
		t.Fatalf("expected probeErr, got %v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := svc.ProbePlugin(ctx, pluginPath); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

func TestConcurrentSubscribeUpdateLoadRace(t *testing.T) {
	store := config.NewMemoryStore(config.Config{})
	svc, err := NewService(Options{ConfigStore: store})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	unsub := svc.Subscribe(func(ev ChangeEvent) {
		_ = ev.Snapshot.Catalog.List(config.ModelFilter{})
	})
	defer unsub()

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 20 {
				id := "model-" + string(rune('a'+idx))
				_, _ = svc.UpsertModel(config.ModelEntry{ID: id, Provider: "openai", Rank: j})
				_, _ = svc.Load()
				_ = svc.Catalog().List(config.ModelFilter{})
			}
		}(i)
	}
	wg.Wait()
}

func TestOrderedBroadcastAndRevisionGuard(t *testing.T) {
	store := config.NewMemoryStore(config.Config{Model: "init", Provider: "openai"})
	svc, err := NewService(Options{ConfigStore: store})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var (
		mu   sync.Mutex
		seen []ChangeEvent
	)
	var once sync.Once
	svc.Subscribe(func(ev ChangeEvent) {
		if ev.Snapshot.Config.Model == "model-a" {
			once.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		mu.Lock()
		seen = append(seen, ev)
		mu.Unlock()
	})

	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		if _, err := svc.SetDefaultModel("model-a", "openai"); err != nil {
			t.Errorf("SetDefaultModel A: %v", err)
		}
	}()
	<-firstEntered

	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		if _, err := svc.SetDefaultModel("model-b", "openai"); err != nil {
			t.Errorf("SetDefaultModel B: %v", err)
		}
	}()
	// Give B a brief moment to persist and enqueue behind A.
	time.Sleep(30 * time.Millisecond)

	close(releaseFirst)
	<-doneA
	<-doneB

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("expected 2 events, got %d", len(seen))
	}
	if seen[0].Snapshot.Config.Model != "model-a" || seen[1].Snapshot.Config.Model != "model-b" {
		t.Fatalf("out-of-order broadcast: %q then %q", seen[0].Snapshot.Config.Model, seen[1].Snapshot.Config.Model)
	}
	if seen[0].Snapshot.Revision >= seen[1].Snapshot.Revision {
		t.Fatalf("expected strictly increasing revisions, got %d then %d", seen[0].Snapshot.Revision, seen[1].Snapshot.Revision)
	}
}

func TestBindProviderCredential(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	store := config.NewMemoryStore(config.Config{})
	creds := config.NewMemoryCredentialManager()
	svc, err := NewService(Options{ConfigStore: store, Credentials: creds})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	if err := svc.SetCredential("openai", "sk-live-test-1234"); err != nil {
		t.Fatalf("SetCredential: %v", err)
	}
	snap, bound, err := svc.BindProviderCredential("openai", "openai")
	if err != nil {
		t.Fatalf("BindProviderCredential: %v", err)
	}
	if !bound {
		t.Fatalf("expected bound=true on empty config")
	}
	if snap.Config.Provider != "openai" || snap.Config.Credential != "openai" {
		t.Fatalf("unexpected bound config: provider=%q cred=%q", snap.Config.Provider, snap.Config.Credential)
	}
	ov, err := svc.CredentialOverview()
	if err != nil {
		t.Fatalf("CredentialOverview: %v", err)
	}
	foundOpenAI := false
	for _, p := range ov.Providers {
		if p.Provider == "openai" {
			foundOpenAI = true
			if !p.Configured || p.Source != config.SourceFile {
				t.Fatalf("expected openai configured from file, got %+v", p)
			}
		}
	}
	if !foundOpenAI {
		t.Fatalf("openai missing from ProviderStatuses")
	}
	val, _, err := creds.Resolve(context.Background(), snap.Config.Credential)
	if err != nil || val != "sk-live-test-1234" {
		t.Fatalf("Resolve bound credential: val=%q err=%v", val, err)
	}

	// Must not overwrite a different active provider when no unbound models match.
	otherStore := config.NewMemoryStore(config.Config{
		Provider:   "anthropic",
		Credential: "anth_key",
		Models: []config.ModelEntry{
			{ID: "gpt-custom", Provider: "openai", Credential: "already_set"},
		},
	})
	otherSvc, err := NewService(Options{ConfigStore: otherStore, Credentials: creds})
	if err != nil {
		t.Fatalf("NewService other: %v", err)
	}
	otherSnap, otherBound, err := otherSvc.BindProviderCredential("openai", "openai_new")
	if err != nil {
		t.Fatalf("BindProviderCredential other: %v", err)
	}
	if otherBound {
		t.Fatalf("expected bound=false when active provider is anthropic and openai model already has credential")
	}
	if otherSnap.Config.Provider != "anthropic" || otherSnap.Config.Credential != "anth_key" || otherSnap.Config.Models[0].Credential != "already_set" {
		t.Fatalf("existing config was clobbered: %+v", otherSnap.Config)
	}

	// Must NOT overwrite implicit default model routing (e.g. model="claude-sonnet-4-6" with provider omitted).
	implicitModelStore := config.NewMemoryStore(config.Config{
		Model: "claude-sonnet-4-6",
	})
	implicitModelSvc, err := NewService(Options{ConfigStore: implicitModelStore, Credentials: creds})
	if err != nil {
		t.Fatalf("NewService implicitModel: %v", err)
	}
	impSnap, impBound, err := implicitModelSvc.BindProviderCredential("openai", "openai_key")
	if err != nil {
		t.Fatalf("BindProviderCredential implicitModel: %v", err)
	}
	if impBound || impSnap.Config.Provider != "" || impSnap.Config.Credential != "" || impSnap.Config.Model != "claude-sonnet-4-6" {
		t.Fatalf("implicit model route was overwritten: bound=%v cfg=%+v", impBound, impSnap.Config)
	}

	// Must NOT overwrite custom top-level BaseURL/Protocol when provider is empty.
	customEPStore := config.NewMemoryStore(config.Config{
		BaseURL:  "https://custom.gw/v1",
		Protocol: "openai",
	})
	customEPSvc, err := NewService(Options{ConfigStore: customEPStore, Credentials: creds})
	if err != nil {
		t.Fatalf("NewService customEP: %v", err)
	}
	epSnap, epBound, err := customEPSvc.BindProviderCredential("openai", "openai_key")
	if err != nil {
		t.Fatalf("BindProviderCredential customEP: %v", err)
	}
	if epBound || epSnap.Config.Provider != "" || epSnap.Config.Credential != "" {
		t.Fatalf("custom endpoint route was overwritten: bound=%v cfg=%+v", epBound, epSnap.Config)
	}

	// When provider is omitted but default model unambiguously infers "openai", binding succeeds.
	inferredStore := config.NewMemoryStore(config.Config{
		Model: "gpt-6.3-astra",
	})
	inferredSvc, err := NewService(Options{ConfigStore: inferredStore, Credentials: creds})
	if err != nil {
		t.Fatalf("NewService inferred: %v", err)
	}
	infSnap, infBound, err := inferredSvc.BindProviderCredential("openai", "openai_key")
	if err != nil {
		t.Fatalf("BindProviderCredential inferred: %v", err)
	}
	if !infBound || infSnap.Config.Provider != "openai" || infSnap.Config.Credential != "openai_key" {
		t.Fatalf("expected inferred openai model bound, got bound=%v cfg=%+v", infBound, infSnap.Config)
	}

	// Implicit first [[models]] entry with duplicate IDs across providers must NOT overwrite top-level provider.
	dupStore := config.NewMemoryStore(config.Config{
		Models: []config.ModelEntry{
			{ID: "shared", Provider: "openai", Credential: "credA"},
			{ID: "shared", Provider: "anthropic", Credential: "credB"},
		},
	})
	dupSvc, err := NewService(Options{ConfigStore: dupStore, Credentials: creds})
	if err != nil {
		t.Fatalf("NewService dup: %v", err)
	}
	dupSnap, dupBound, err := dupSvc.BindProviderCredential("anthropic", "credB_new")
	if err != nil {
		t.Fatalf("BindProviderCredential dup: %v", err)
	}
	if dupBound || dupSnap.Config.Provider != "" || dupSnap.Config.Credential != "" {
		t.Fatalf("implicit first [[models]] route was altered: bound=%v cfg=%+v", dupBound, dupSnap.Config)
	}
}
