package settings

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
)

type subscriber struct {
	id uint64
	fn func(ChangeEvent)
}

// Service coordinates safe config updates, catalog rebuilds, redacted
// credentials, directory trust, and trust-aware extension scanning.
type Service struct {
	configStore    *config.Store
	creds          *config.CredentialManager
	trustMgr       *trust.Manager
	pluginsDir     string
	extraSkillDirs []string
	discoverFunc   func(ctx context.Context, req config.DiscoverRequest, creds *config.CredentialManager) ([]config.ModelEntry, error)
	probeFunc      func(ctx context.Context, pluginPath string) (config.PluginDetail, error)

	// writeMu serializes Load/Update operations with catalog swaps and revision
	// assignment so a slower read or write never regresses the in-memory catalog
	// behind disk state. Never held while invoking subscriber callbacks.
	writeMu sync.Mutex
	rev     uint64

	// Ordered FIFO broadcast queue guaranteeing subscribers observe events in
	// strict write revision order without holding writeMu across callbacks.
	latest      ConfigSnapshot
	dispatchMu  sync.Mutex
	dispatching bool
	eventQ      []ChangeEvent

	mu        sync.RWMutex
	catalog   *config.Catalog
	nextSubID uint64
	subs      []subscriber
}

// NewService constructs a settings Service backed by opts.ConfigStore.
func NewService(opts Options) (*Service, error) {
	if opts.ConfigStore == nil {
		return nil, fmt.Errorf("settings: ConfigStore must not be nil")
	}
	discoverFn := opts.DiscoverFunc
	if discoverFn == nil {
		discoverFn = config.DiscoverModels
	}
	probeFn := opts.ProbeFunc
	if probeFn == nil {
		probeFn = config.ProbePlugin
	}

	var initialModels []config.ModelEntry
	if res, err := opts.ConfigStore.Load(); err == nil {
		initialModels = res.Config.Models
	}
	return &Service{
		configStore:    opts.ConfigStore,
		creds:          opts.Credentials,
		trustMgr:       opts.TrustMgr,
		pluginsDir:     strings.TrimSpace(opts.PluginsDir),
		extraSkillDirs: slices.Clone(opts.ExtraSkillDirs),
		discoverFunc:   discoverFn,
		probeFunc:      probeFn,
		catalog:        config.NewCatalog(initialModels),
	}, nil
}

// Catalog returns the current model catalog pointer.
func (s *Service) Catalog() *config.Catalog {
	s.mu.RLock()
	cat := s.catalog
	s.mu.RUnlock()
	return cat
}

// Load reads config.toml, refreshes the in-memory catalog, and returns a
// sanitized ConfigSnapshot (APIKey always cleared).
func (s *Service) Load() (ConfigSnapshot, error) {
	s.writeMu.Lock()
	res, err := s.configStore.Load()
	if err != nil {
		s.writeMu.Unlock()
		return ConfigSnapshot{ConfigPath: s.configStore.Path()}, err
	}
	cat := config.NewCatalog(res.Config.Models)
	s.mu.Lock()
	s.catalog = cat
	s.mu.Unlock()
	path := res.Path
	if path == "" {
		path = s.configStore.Path()
	}
	snap := buildSnapshot(s.rev, res.Config, res.Diagnostics, cat, path)
	s.writeMu.Unlock()
	return snap, nil
}

// SaveConfig updates ONLY the editable top-level default connection/model
// fields while strictly preserving cur.APIKey, Models, DisabledPlugins, and
// all unedited TOML sections (Memory, Checkpoint, Compaction, Dream, etc.).
func (s *Service) SaveConfig(cfg config.Config) (ConfigSnapshot, error) {
	return s.updateConfig(func(cur *config.Config) error {
		cur.Model = strings.TrimSpace(cfg.Model)
		cur.Provider = strings.TrimSpace(cfg.Provider)
		cur.Protocol = strings.TrimSpace(cfg.Protocol)
		cur.BaseURL = strings.TrimSpace(cfg.BaseURL)
		cur.Credential = strings.TrimSpace(cfg.Credential)
		cur.ThinkingLevel = strings.TrimSpace(cfg.ThinkingLevel)
		return nil
	})
}

// Subscribe registers fn for config change notifications and returns an
// idempotent unsubscribe function.
func (s *Service) Subscribe(fn func(ChangeEvent)) func() {
	if fn == nil {
		return func() {}
	}
	s.mu.Lock()
	s.nextSubID++
	id := s.nextSubID
	s.subs = append(s.subs, subscriber{id: id, fn: fn})
	s.mu.Unlock()

	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, sub := range s.subs {
			if sub.id == id {
				s.subs = append(s.subs[:i], s.subs[i+1:]...)
				return
			}
		}
	}
}

func (s *Service) updateConfig(mut func(*config.Config) error) (ConfigSnapshot, error) {
	return s.updateConfigWithExtraDiags(func(cur *config.Config) ([]config.Diagnostic, error) {
		return nil, mut(cur)
	})
}

func (s *Service) updateConfigWithExtraDiags(mut func(*config.Config) ([]config.Diagnostic, error)) (ConfigSnapshot, error) {
	s.writeMu.Lock()
	var savedRaw config.Config
	var extraDiags []config.Diagnostic
	diags, err := s.configStore.Update(func(cur *config.Config) error {
		ed, err := mut(cur)
		if err != nil {
			return err
		}
		extraDiags = ed
		savedRaw = cloneConfig(*cur)
		return nil
	})
	if err == nil && len(extraDiags) > 0 {
		diags = append(slices.Clone(diags), extraDiags...)
	}
	if err != nil {
		cat := s.Catalog()
		path := s.configStore.Path()
		s.writeMu.Unlock()
		return ConfigSnapshot{
			Config:          sanitizeConfig(savedRaw),
			Diagnostics:     slices.Clone(diags),
			Catalog:         cat,
			ConfigPath:      path,
			HasInlineAPIKey: strings.TrimSpace(savedRaw.APIKey) != "",
		}, err
	}

	cat := config.NewCatalog(savedRaw.Models)
	s.mu.Lock()
	s.catalog = cat
	s.mu.Unlock()
	s.rev++
	snap := buildSnapshot(s.rev, savedRaw, diags, cat, s.configStore.Path())
	s.dispatchMu.Lock()
	s.latest = snap
	s.eventQ = append(s.eventQ, ChangeEvent{Snapshot: snap})
	shouldDispatch := !s.dispatching
	if shouldDispatch {
		s.dispatching = true
	}
	s.dispatchMu.Unlock()
	s.writeMu.Unlock()

	if shouldDispatch {
		s.flushEvents()
	}
	return snap, nil
}

// emitCredentialsChanged broadcasts a new revision snapshot after a named
// credential mutation (rotate/delete) so runtime consumers refresh open idle
// session handles and never keep stale credentials.
func (s *Service) emitCredentialsChanged() {
	s.writeMu.Lock()
	res, err := s.configStore.Load()
	if err != nil {
		s.writeMu.Unlock()
		return
	}
	cat := s.Catalog()
	s.rev++
	path := res.Path
	if path == "" {
		path = s.configStore.Path()
	}
	snap := buildSnapshot(s.rev, res.Config, res.Diagnostics, cat, path)
	s.dispatchMu.Lock()
	s.latest = snap
	s.eventQ = append(s.eventQ, ChangeEvent{Snapshot: snap})
	shouldDispatch := !s.dispatching
	if shouldDispatch {
		s.dispatching = true
	}
	s.dispatchMu.Unlock()
	s.writeMu.Unlock()

	if shouldDispatch {
		s.flushEvents()
	}
}

// LatestChange returns the last published settings without disk IO, even if
// callbacks are still queued. Subscribe before reading to avoid a delivery gap.
func (s *Service) LatestChange() ConfigSnapshot {
	s.dispatchMu.Lock()
	defer s.dispatchMu.Unlock()
	snap := s.latest
	snap.Config = cloneConfig(snap.Config)
	snap.Diagnostics = slices.Clone(snap.Diagnostics)
	return snap
}

func (s *Service) flushEvents() {
	done := false
	defer func() {
		if !done {
			s.dispatchMu.Lock()
			s.dispatching = false
			s.dispatchMu.Unlock()
		}
	}()
	for {
		s.dispatchMu.Lock()
		if len(s.eventQ) == 0 {
			s.dispatching = false
			done = true
			s.dispatchMu.Unlock()
			return
		}
		batch := s.eventQ
		s.eventQ = nil
		s.dispatchMu.Unlock()

		for _, ev := range batch {
			s.broadcast(ev)
		}
	}
}

func (s *Service) broadcast(ev ChangeEvent) {
	s.mu.RLock()
	var fns []func(ChangeEvent)
	if len(s.subs) > 0 {
		fns = make([]func(ChangeEvent), len(s.subs))
		for i, sub := range s.subs {
			fns[i] = sub.fn
		}
	}
	s.mu.RUnlock()

	for _, fn := range fns {
		safeInvoke(fn, ev)
	}
}

func safeInvoke(fn func(ChangeEvent), ev ChangeEvent) {
	defer func() {
		_ = recover()
	}()
	fn(ev)
}

func buildSnapshot(rev uint64, raw config.Config, diags []config.Diagnostic, cat *config.Catalog, path string) ConfigSnapshot {
	return ConfigSnapshot{
		Revision:        rev,
		Config:          sanitizeConfig(raw),
		Diagnostics:     slices.Clone(diags),
		Catalog:         cat,
		ConfigPath:      path,
		HasInlineAPIKey: strings.TrimSpace(raw.APIKey) != "",
	}
}

func sanitizeConfig(cfg config.Config) config.Config {
	out := cloneConfig(cfg)
	out.APIKey = ""
	return out
}

func cloneConfig(cfg config.Config) config.Config {
	out := cfg
	out.AllowedTools = slices.Clone(cfg.AllowedTools)
	out.DisallowedTools = slices.Clone(cfg.DisallowedTools)
	out.Prompts = slices.Clone(cfg.Prompts)
	out.DisabledPlugins = slices.Clone(cfg.DisabledPlugins)
	if cfg.Models != nil {
		out.Models = make([]config.ModelEntry, len(cfg.Models))
		for i, m := range cfg.Models {
			out.Models[i] = cloneModelEntry(m)
		}
	}
	out.Memory = cloneMemorySettings(cfg.Memory)
	out.Checkpoint = cloneCheckpointSettings(cfg.Checkpoint)
	out.Dream = cloneDreamSettings(cfg.Dream)
	return out
}

func cloneModelEntry(m config.ModelEntry) config.ModelEntry {
	out := m
	out.Tags = slices.Clone(m.Tags)
	if m.SamplingParamsByThinkingLevel != nil {
		out.SamplingParamsByThinkingLevel = make(map[string]config.SamplingParams, len(m.SamplingParamsByThinkingLevel))
		for k, v := range m.SamplingParamsByThinkingLevel {
			var sp config.SamplingParams
			if v.Temperature != nil {
				t := *v.Temperature
				sp.Temperature = &t
			}
			if v.TopP != nil {
				tp := *v.TopP
				sp.TopP = &tp
			}
			out.SamplingParamsByThinkingLevel[k] = sp
		}
	}
	if m.Compaction != nil {
		cp := *m.Compaction
		out.Compaction = &cp
	}
	if m.ImageLimits != nil {
		cp := *m.ImageLimits
		out.ImageLimits = &cp
	}
	return out
}

func cloneMemorySettings(ms config.MemorySettings) config.MemorySettings {
	out := ms
	if ms.Enabled != nil {
		v := *ms.Enabled
		out.Enabled = &v
	}
	if ms.ReconcileOnSearch != nil {
		v := *ms.ReconcileOnSearch
		out.ReconcileOnSearch = &v
	}
	if ms.SearchScoreFloor != nil {
		v := *ms.SearchScoreFloor
		out.SearchScoreFloor = &v
	}
	return out
}

func cloneCheckpointSettings(cs config.CheckpointSettings) config.CheckpointSettings {
	out := cs
	out.Thresholds = slices.Clone(cs.Thresholds)
	out.PushCaps = maps.Clone(cs.PushCaps)
	return out
}

func cloneDreamSettings(ds config.DreamSettings) config.DreamSettings {
	out := ds
	if ds.Enabled != nil {
		v := *ds.Enabled
		out.Enabled = &v
	}
	return out
}
