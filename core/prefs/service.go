// Package prefs persists desktop-only preferences independently of the SDK.
package prefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Preferences struct {
	CloseToTray          bool   `json:"close_to_tray"`
	NotificationsEnabled bool   `json:"notifications_enabled"`
	NotifyOnComplete     bool   `json:"notify_on_complete"`
	NotifyOnError        bool   `json:"notify_on_error"`
	NotifyOnApproval     bool   `json:"notify_on_approval"`
	GlobalShortcut       string `json:"global_shortcut"`
	ThemeMode            string `json:"theme_mode"`
	PendingDownloads     *bool  `json:"pending_automatic_downloads,omitempty"`
	IncludePrereleases   *bool  `json:"include_prereleases,omitempty"`
}

func defaults() Preferences {
	return Preferences{
		CloseToTray:          true,
		NotificationsEnabled: true,
		NotifyOnComplete:     true,
		NotifyOnError:        true,
		NotifyOnApproval:     true,
		GlobalShortcut:       "CmdOrCtrl+Shift+Space",
		ThemeMode:            "system",
	}
}

func (p Preferences) clone() Preferences {
	if p.PendingDownloads != nil {
		p.PendingDownloads = new(*p.PendingDownloads)
	}
	if p.IncludePrereleases != nil {
		v := *p.IncludePrereleases
		p.IncludePrereleases = &v
	}
	return p
}

func (p Preferences) validate() error {
	switch p.ThemeMode {
	case "light", "dark", "system":
	default:
		return errors.New("invalid theme mode")
	}
	if strings.TrimSpace(p.GlobalShortcut) != p.GlobalShortcut || strings.ContainsAny(p.GlobalShortcut, "\r\n\x00") {
		return errors.New("invalid shortcut")
	}
	return nil
}

type Snapshot struct {
	Preferences
	Revision uint64
}

type Service struct {
	path    string
	write   sync.Mutex
	mu      sync.RWMutex
	current Snapshot
	next    uint64
	subs    map[uint64]func(Snapshot)
}

// NewService always returns a usable service. An error is a recoverable
// warning. A bad file is left untouched until the user changes a preference.
func NewService(path string) (*Service, error) {
	s := &Service{path: path, current: Snapshot{Preferences: defaults()}, subs: make(map[uint64]func(Snapshot))}
	if path == "" {
		return s, errors.New("desktop preferences path unavailable")
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	p := defaults()
	// Reject nulls for non-optional fields instead of treating them as defaults.
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(data, &fields); err != nil {
		return s, err
	}
	if fields == nil {
		return s, errors.New("expected desktop preferences object")
	}
	for k, v := range fields {
		if string(v) == "null" && k != "include_prereleases" {
			return s, fmt.Errorf("invalid preference %q", k)
		}
	}
	if err = json.Unmarshal(data, &p); err != nil {
		return s, err
	}
	if err = p.validate(); err != nil {
		return s, err
	}
	s.current.Preferences = p
	return s, nil
}

func (s *Service) Get() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return Snapshot{s.current.Preferences.clone(), s.current.Revision}
}

// Subscribe observes successful writes. Callbacks may overlap or arrive out of
// order, so consumers compare revisions. Unsubscribe does not drain callbacks.
func (s *Service) Subscribe(fn func(Snapshot)) func() {
	if fn == nil {
		return func() {}
	}
	s.mu.Lock()
	s.next++
	id := s.next
	s.subs[id] = fn
	s.mu.Unlock()
	return func() { s.mu.Lock(); delete(s.subs, id); s.mu.Unlock() }
}

// Update serializes read-modify-write without blocking readers on disk IO.
// The edit callback must not call Update on the same service.
func (s *Service) Update(edit func(*Preferences)) error {
	s.write.Lock()
	next := s.Get()
	edit(&next.Preferences)
	if err := s.save(next.Preferences); err != nil {
		s.write.Unlock()
		return err
	}
	next.Revision++
	s.mu.Lock()
	s.current = Snapshot{next.Preferences.clone(), next.Revision}
	listeners := make([]func(Snapshot), 0, len(s.subs))
	for _, fn := range s.subs {
		listeners = append(listeners, fn)
	}
	s.mu.Unlock()
	s.write.Unlock()
	for _, fn := range listeners {
		fn(Snapshot{next.Preferences.clone(), next.Revision})
	}
	return nil
}

func (s *Service) save(p Preferences) error {
	if s.path == "" {
		return errors.New("desktop preferences path unavailable")
	}
	if err := p.validate(); err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".desktop-prefs-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	err = enc.Encode(p)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), s.path)
}
