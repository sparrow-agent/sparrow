package settings

import (
	"context"
	"fmt"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/config"
)

// SetDefaultModel updates the top-level default model and provider while
// preserving all other fields and broadcasting a ChangeEvent.
func (s *Service) SetDefaultModel(modelID, provider string) (ConfigSnapshot, error) {
	trimmedID := strings.TrimSpace(modelID)
	if trimmedID == "" {
		return ConfigSnapshot{}, fmt.Errorf("settings: default model ID must not be empty")
	}
	trimmedProvider := strings.TrimSpace(provider)
	return s.updateConfig(func(cur *config.Config) error {
		cur.Model = trimmedID
		cur.Provider = trimmedProvider
		return nil
	})
}

// UpsertModel updates an existing [[models]] entry matching (provider, id)
// case-insensitively on provider, or appends a new entry.
func (s *Service) UpsertModel(entry config.ModelEntry) (ConfigSnapshot, error) {
	normalized, err := normalizeModelEntry(entry)
	if err != nil {
		return ConfigSnapshot{}, err
	}
	return s.updateConfig(func(cur *config.Config) error {
		upsertModelLocked(cur, normalized)
		return nil
	})
}

// ReplaceModel replaces the entry identified by (origProvider, origID) in place
// (allowing edits that rename ID or Provider) and deduplicates if the target
// key already exists elsewhere. When origID is empty, it behaves like UpsertModel.
func (s *Service) ReplaceModel(origProvider, origID string, entry config.ModelEntry) (ConfigSnapshot, error) {
	normalized, err := normalizeModelEntry(entry)
	if err != nil {
		return ConfigSnapshot{}, err
	}
	origID = strings.TrimSpace(origID)
	origProvider = strings.TrimSpace(origProvider)
	if origID == "" {
		return s.updateConfig(func(cur *config.Config) error {
			upsertModelLocked(cur, normalized)
			return nil
		})
	}
	return s.updateConfig(func(cur *config.Config) error {
		origIdx := findModelIndex(cur.Models, origProvider, origID)
		if origIdx < 0 {
			upsertModelLocked(cur, normalized)
			return nil
		}
		cur.Models[origIdx] = normalized
		// Remove any duplicate matching the new key at a different slot.
		filtered := cur.Models[:0]
		for i, m := range cur.Models {
			if i != origIdx && modelKeyMatches(m, normalized.Provider, normalized.ID) {
				continue
			}
			filtered = append(filtered, m)
		}
		cur.Models = filtered
		return nil
	})
}

// DeleteModel removes the [[models]] entry matching (provider, id). When the
// deleted model matches the active default model, a warning diagnostic is
// appended to the returned snapshot so the UI prompts the user to re-select.
func (s *Service) DeleteModel(provider, id string) (ConfigSnapshot, error) {
	trimmedID := strings.TrimSpace(id)
	trimmedProvider := strings.TrimSpace(provider)
	if trimmedID == "" {
		return ConfigSnapshot{}, fmt.Errorf("settings: model ID must not be empty")
	}

	return s.updateConfigWithExtraDiags(func(cur *config.Config) ([]config.Diagnostic, error) {
		idx := findModelIndex(cur.Models, trimmedProvider, trimmedID)
		if idx < 0 {
			return nil, fmt.Errorf("settings: model %q (provider %q) not found", trimmedID, trimmedProvider)
		}
		cur.Models = append(cur.Models[:idx], cur.Models[idx+1:]...)
		if strings.TrimSpace(cur.Model) == trimmedID &&
			(strings.TrimSpace(cur.Provider) == "" || strings.EqualFold(strings.TrimSpace(cur.Provider), trimmedProvider)) {
			return []config.Diagnostic{{
				Severity: config.SeverityWarning,
				Field:    "model",
				Message:  fmt.Sprintf("已删除当前默认模型 %q，请重新选择默认模型", trimmedID),
			}}, nil
		}
		return nil, nil
	})
}

// DiscoverModels queries a remote or local endpoint for available models and
// merges returned entries into the in-memory catalog temporarily.
func (s *Service) DiscoverModels(ctx context.Context, req config.DiscoverRequest) ([]config.ModelEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	entries, err := s.discoverFunc(ctx, req, s.creds)
	if err != nil {
		return nil, err
	}
	if len(entries) > 0 {
		if cat := s.Catalog(); cat != nil {
			cat.MergeDiscovered(req.Provider, entries)
		}
	}
	out := make([]config.ModelEntry, len(entries))
	for i, e := range entries {
		out[i] = cloneModelEntry(e)
	}
	return out, nil
}

// ImportDiscoveredModels atomically upserts all valid entries into [[models]]
// in a single write and broadcasts one ChangeEvent.
func (s *Service) ImportDiscoveredModels(entries []config.ModelEntry) (ConfigSnapshot, error) {
	normalized := make([]config.ModelEntry, 0, len(entries))
	for _, e := range entries {
		n, err := normalizeModelEntry(e)
		if err != nil {
			continue
		}
		normalized = append(normalized, n)
	}
	if len(normalized) == 0 {
		return ConfigSnapshot{}, fmt.Errorf("settings: no valid models to import")
	}
	return s.updateConfig(func(cur *config.Config) error {
		for _, m := range normalized {
			upsertModelLocked(cur, m)
		}
		return nil
	})
}

func normalizeModelEntry(entry config.ModelEntry) (config.ModelEntry, error) {
	cp := cloneModelEntry(entry)
	cp.ID = strings.TrimSpace(cp.ID)
	if cp.ID == "" {
		return config.ModelEntry{}, fmt.Errorf("settings: model ID must not be empty")
	}
	cp.Label = strings.TrimSpace(cp.Label)
	cp.Badge = strings.TrimSpace(cp.Badge)
	cp.Provider = strings.TrimSpace(cp.Provider)
	cp.BaseURL = strings.TrimSpace(cp.BaseURL)
	cp.Protocol = strings.TrimSpace(cp.Protocol)
	cp.Credential = strings.TrimSpace(cp.Credential)
	cp.ThinkingLevel = strings.TrimSpace(cp.ThinkingLevel)
	return cp, nil
}

func modelKeyMatches(m config.ModelEntry, provider, id string) bool {
	return strings.TrimSpace(m.ID) == id && strings.EqualFold(strings.TrimSpace(m.Provider), provider)
}

func findModelIndex(list []config.ModelEntry, provider, id string) int {
	for i, m := range list {
		if modelKeyMatches(m, provider, id) {
			return i
		}
	}
	return -1
}

func upsertModelLocked(cur *config.Config, entry config.ModelEntry) {
	if idx := findModelIndex(cur.Models, entry.Provider, entry.ID); idx >= 0 {
		cur.Models[idx] = entry
		return
	}
	cur.Models = append(cur.Models, entry)
}
