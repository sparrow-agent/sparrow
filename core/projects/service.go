// Package projects groups persisted sessions by working directory, tracks
// registered empty project folders, validates directory existence, and handles
// searching and cross-directory session forking.
package projects

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

// ProjectView represents one project directory grouping in the sidebar.
type ProjectView struct {
	// Cwd is the cleaned working directory path (empty for sessions without a Cwd).
	Cwd string `json:"cwd"`
	// Name is the display base name of Cwd.
	Name string `json:"name"`
	// Exists reports whether Cwd currently exists and is a directory on disk.
	Exists bool `json:"exists"`
	// Sessions holds the group's sessions ordered by UpdatedAt descending.
	Sessions []session.Summary `json:"sessions"`
}

// Service manages project grouping, empty-project registration, and cross-Cwd
// session forking on top of a session.Store.
type Service struct {
	subMu    sync.Mutex
	subs     map[uint64]func()
	nextSub  uint64
	store    session.Store
	registry *projectRegistry
	clock    func() time.Time
}

// NewService constructs a Service backed by store and an optional JSON registry
// file at registryPath (e.g. filepath.Join(sparrowHome, "desktop-projects.json")).
// When registryPath is empty, registered empty projects are tracked in memory only.
func NewService(store session.Store, registryPath string) (*Service, error) {
	if store == nil {
		return nil, fmt.Errorf("projects: session store must not be nil")
	}
	reg, err := newProjectRegistry(registryPath)
	if err != nil {
		return nil, err
	}
	return &Service{
		store:    store,
		registry: reg,
		clock:    time.Now,
	}, nil
}

// RegisterProject records cwd as a user-selected project directory so it
// appears in List even before any session messages are persisted.
func (s *Service) RegisterProject(cwd string) error {
	return s.RegisterChecked(cwd, nil)
}

// RegisterChecked validates a selected identity under the registry lock.
func (s *Service) RegisterChecked(cwd string, check func() error) error {
	return s.register(cwd, check, nil)
}
func (s *Service) RegisterCreated(origin gitx.Origin, check func() error) error {
	return s.register(origin.Path, check, &origin)
}
func (s *Service) register(cwd string, check func() error, origin *gitx.Origin) error {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return gateErr
	}
	defer leave()
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return fmt.Errorf("projects: project directory must not be empty")
	}
	if err := s.registry.register(trimmed, s.clock(), check, origin); err != nil {
		return err
	}
	s.notifyProjects()
	return nil
}
func (s *Service) notifyProjects() {
	s.subMu.Lock()
	listeners := make([]func(), 0, len(s.subs))
	for _, fn := range s.subs {
		listeners = append(listeners, fn)
	}
	s.subMu.Unlock()
	for _, fn := range listeners {
		fn()
	}
}

// Subscribe announces persisted changes. Subscribers reload the current list.
func (s *Service) Subscribe(fn func()) func() {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.subs == nil {
		s.subs = make(map[uint64]func())
	}
	s.nextSub++
	id := s.nextSub
	s.subs[id] = fn
	return func() { s.subMu.Lock(); delete(s.subs, id); s.subMu.Unlock() }
}

// List calls store.List and session.GroupByCwd, merges registered empty project
// directories, checks directory existence, and orders groups by most recent
// activity descending (keeping any empty-Cwd group last).
func (s *Service) List(ctx context.Context) ([]ProjectView, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	summaries, err := s.store.List(session.ListFilter{IncludeAll: true})
	if err != nil {
		return nil, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	grouped := session.GroupByCwd(summaries)

	type bucket struct {
		view       ProjectView
		latestTime time.Time
	}
	byKey := make(map[string]*bucket, len(grouped))
	keys := make([]string, 0, len(grouped))

	for _, g := range grouped {
		cwd := g.Cwd
		if cwd != "" {
			cwd = filepath.Clean(cwd)
		}
		key := normalizeCwd(cwd)
		var latest time.Time
		if len(g.Sessions) > 0 {
			latest = g.Sessions[0].UpdatedAt
		}
		byKey[key] = &bucket{
			view: ProjectView{
				Cwd:      cwd,
				Name:     projectDisplayName(cwd),
				Exists:   dirExists(cwd),
				Sessions: append([]session.Summary(nil), g.Sessions...),
			},
			latestTime: latest,
		}
		keys = append(keys, key)
	}

	for _, rec := range s.registry.snapshot() {
		key := normalizeCwd(rec.Cwd)
		if b, ok := byKey[key]; ok {
			if rec.RegisteredAt.After(b.latestTime) {
				b.latestTime = rec.RegisteredAt
			}
			continue
		}
		byKey[key] = &bucket{
			view: ProjectView{
				Cwd:    rec.Cwd,
				Name:   projectDisplayName(rec.Cwd),
				Exists: dirExists(rec.Cwd),
			},
			latestTime: rec.RegisteredAt,
		}
		keys = append(keys, key)
	}

	buckets := make([]*bucket, 0, len(keys))
	for _, k := range keys {
		buckets = append(buckets, byKey[k])
	}
	sort.SliceStable(buckets, func(i, j int) bool {
		ci, cj := buckets[i].view.Cwd, buckets[j].view.Cwd
		if ci == "" && cj != "" {
			return false
		}
		if ci != "" && cj == "" {
			return true
		}
		if !buckets[i].latestTime.Equal(buckets[j].latestTime) {
			return buckets[i].latestTime.After(buckets[j].latestTime)
		}
		return ci < cj
	})

	views := make([]ProjectView, len(buckets))
	for i, b := range buckets {
		views[i] = b.view
	}
	return views, nil
}

// CheckCwd validates that dir is non-empty, exists, and is a directory.
// When validation fails it returns *session.MissingCwdError.
func CheckCwd(sessionID, dir string) error {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return &session.MissingCwdError{
			SessionID:   sessionID,
			OriginalCwd: dir,
			Cause:       fmt.Errorf("empty working directory"),
		}
	}
	cleaned := filepath.Clean(trimmed)
	info, err := os.Stat(cleaned)
	if err != nil {
		return &session.MissingCwdError{
			SessionID:   sessionID,
			OriginalCwd: cleaned,
			Cause:       err,
		}
	}
	if !info.IsDir() {
		return &session.MissingCwdError{
			SessionID:   sessionID,
			OriginalCwd: cleaned,
			Cause:       fmt.Errorf("%q is not a directory", cleaned),
		}
	}
	return nil
}

// ForkFromEntry forks sessionID starting at fromEntryID into targetCwd and
// registers targetCwd in the project list.
func (s *Service) ForkFromEntry(sessionID, fromEntryID, targetCwd, title string) (*session.Summary, error) {
	return s.forkFromEntry(sessionID, fromEntryID, targetCwd, title, false)
}

func (s *Service) forkFromEntry(sessionID, fromEntryID, targetCwd, title string, allowEmptyRoot bool) (*session.Summary, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return nil, gateErr
	}
	defer leave()
	if !allowEmptyRoot && strings.TrimSpace(fromEntryID) == "" {
		return nil, fmt.Errorf("projects: fromEntryID must not be empty")
	}
	if err := CheckCwd(sessionID, targetCwd); err != nil {
		return nil, err
	}
	cleanedCwd := filepath.Clean(strings.TrimSpace(targetCwd))
	summary, err := s.store.Fork(sessionID, fromEntryID, session.ForkOptions{
		Cwd:   cleanedCwd,
		Title: title,
	})
	if err != nil {
		return nil, err
	}
	if err := s.RegisterProject(cleanedCwd); err != nil {
		return summary, err
	}
	return summary, nil
}

// ForkToNewCwd forks sessionID from its active leaf into targetCwd and
// registers targetCwd in the project list. Empty sessions (header only, zero
// entries) are allowed and fork with an empty entry list.
func (s *Service) ForkToNewCwd(sessionID, targetCwd, title string) (*session.Summary, error) {
	if err := CheckCwd(sessionID, targetCwd); err != nil {
		return nil, err
	}
	// Store.Fork copies zero entries when fromEntryID is empty, so resolve the
	// source session's latest leaf ID first to preserve full history.
	tr, err := s.store.Get(sessionID)
	if err != nil {
		return nil, err
	}
	fromEntryID := tr.LeafID
	if fromEntryID == "" && len(tr.Entries) > 0 {
		fromEntryID = tr.Entries[len(tr.Entries)-1].ID
	}
	return s.forkFromEntry(sessionID, fromEntryID, targetCwd, title, true)
}

// Search performs a case-insensitive filter across project names, paths, and
// session titles, models, and providers. An empty query returns a cloned copy
// of groups.
func Search(groups []ProjectView, query string) []ProjectView {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		out := make([]ProjectView, len(groups))
		for i, g := range groups {
			g.Sessions = append([]session.Summary(nil), g.Sessions...)
			out[i] = g
		}
		return out
	}

	var out []ProjectView
	for _, g := range groups {
		projectMatch := strings.Contains(strings.ToLower(g.Name), q) ||
			strings.Contains(strings.ToLower(g.Cwd), q)
		if projectMatch {
			cp := g
			if len(g.Sessions) > 0 {
				cp.Sessions = append([]session.Summary(nil), g.Sessions...)
			}
			out = append(out, cp)
			continue
		}

		var matched []session.Summary
		for _, sess := range g.Sessions {
			if strings.Contains(strings.ToLower(sess.Title), q) ||
				strings.Contains(strings.ToLower(sess.Model), q) ||
				strings.Contains(strings.ToLower(sess.Provider), q) {
				matched = append(matched, sess)
			}
		}
		if len(matched) > 0 {
			cp := g
			cp.Sessions = matched
			out = append(out, cp)
		}
	}
	return out
}

func projectDisplayName(cwd string) string {
	if cwd == "" {
		return ""
	}
	return filepath.Base(cwd)
}

func dirExists(cwd string) bool {
	if cwd == "" {
		return false
	}
	info, err := os.Stat(cwd)
	return err == nil && info.IsDir()
}

// ManagedOrigin is only a claim after restart until Git verifies both links.
func (s *Service) ManagedOrigin(ctx context.Context, path string) (gitx.Origin, bool) {
	for _, rec := range s.registry.snapshot() {
		if rec.Cwd == path && rec.Origin != nil && rec.Origin.Path == path && rec.Origin.Matches(ctx) {
			return *rec.Origin, true
		}
	}
	return gitx.Origin{}, false
}

// ForgetRemoved only changes local registration. Never remove session history
// or touch a path that has been recreated since Git finished.
func (s *Service) ForgetRemoved(o gitx.Origin) error {
	r := s.registry
	r.mu.Lock()
	if _, e := os.Lstat(o.Path); !os.IsNotExist(e) {
		r.mu.Unlock()
		return gitx.ErrStale
	}
	rec, ok := r.entries[o.Path]
	if !ok || rec.Origin == nil || *rec.Origin != o {
		r.mu.Unlock()
		return gitx.ErrStale
	}
	delete(r.entries, o.Path)
	if e := r.saveEntriesLocked(r.entries); e != nil {
		r.entries[o.Path] = rec
		r.mu.Unlock()
		return e
	}
	r.mu.Unlock()
	s.notifyProjects()
	return nil
}
