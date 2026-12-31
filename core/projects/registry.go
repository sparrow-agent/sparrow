package projects

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/sparrow-agent/sparrow/core/gitx"
)

type registryRecord struct {
	Origin       *gitx.Origin `json:"origin,omitempty"`
	Cwd          string       `json:"cwd"`
	RegisteredAt time.Time    `json:"registeredAt"`
}

type registryFile struct {
	Projects []registryRecord `json:"projects"`
}

type projectRegistry struct {
	path string
	mu   sync.Mutex
	// keyed by canonical normalizeCwd(cwd)
	entries map[string]registryRecord
}

func newProjectRegistry(path string) (*projectRegistry, error) {
	r := &projectRegistry{
		path:    path,
		entries: make(map[string]registryRecord),
	}
	if path == "" {
		return r, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return r, nil
		}
		return nil, fmt.Errorf("projects: read registry %s: %w", path, err)
	}
	if len(raw) == 0 {
		return r, nil
	}
	var f registryFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("projects: parse registry %s: %w", path, err)
	}
	for _, rec := range f.Projects {
		if rec.Cwd == "" {
			continue
		}
		cleaned := filepath.Clean(rec.Cwd)
		key := normalizeCwd(cleaned)
		r.entries[key] = registryRecord{
			Cwd:          cleaned,
			RegisteredAt: rec.RegisteredAt, Origin: rec.Origin,
		}
	}
	return r, nil
}

func (r *projectRegistry) register(cwd string, now time.Time, check func() error, origin *gitx.Origin) error {
	cleaned := filepath.Clean(cwd)
	key := cleaned
	if check == nil {
		key = normalizeCwd(cleaned)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	next := make(map[string]registryRecord, len(r.entries)+1)
	for k, v := range r.entries {
		next[k] = v
	}
	if prev := next[key].Origin; origin == nil && prev != nil && prev.Path == cleaned && prev.SameDirectories() {
		origin = prev
	}
	next[key] = registryRecord{Origin: origin,
		Cwd:          cleaned,
		RegisteredAt: now.UTC(),
	}
	if err := r.saveEntriesLocked(next); err != nil {
		return err
	}
	r.entries = next
	return nil
}

func (r *projectRegistry) snapshot() []registryRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]registryRecord, 0, len(r.entries))
	for _, rec := range r.entries {
		out = append(out, rec)
	}
	return out
}

func (r *projectRegistry) saveEntriesLocked(entries map[string]registryRecord) error {
	if r.path == "" {
		return nil
	}
	dir := filepath.Dir(r.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("projects: create registry dir: %w", err)
	}

	records := make([]registryRecord, 0, len(entries))
	for _, rec := range entries {
		records = append(records, rec)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].Cwd < records[j].Cwd
	})

	data, err := json.MarshalIndent(registryFile{Projects: records}, "", "  ")
	if err != nil {
		return fmt.Errorf("projects: marshal registry: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, filepath.Base(r.path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("projects: create temp registry file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("projects: write temp registry file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("projects: close temp registry file: %w", err)
	}
	if err := os.Rename(tmpPath, r.path); err != nil {
		cleanup()
		return fmt.Errorf("projects: rename registry file: %w", err)
	}
	return nil
}

func normalizeCwd(cwd string) string {
	if cwd == "" {
		return ""
	}
	cleaned := filepath.Clean(cwd)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}
	return cleaned
}
