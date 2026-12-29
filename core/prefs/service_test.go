package prefs

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestPreferences(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		bad        bool
	}{
		{"missing", "", false}, {"partial", `{"theme_mode":"dark","global_shortcut":"","notifications_enabled":false,"include_prereleases":false}`, false},
		{"corrupt", "{", true}, {"invalid", `{"theme_mode":"blue"}`, true}, {"null", "null", true}, {"null mode", `{"theme_mode":null}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "desktop-prefs.json")
			if tc.data != "" {
				if err := os.WriteFile(path, []byte(tc.data), 0644); err != nil {
					t.Fatal(err)
				}
			}
			s, err := NewService(path)
			if (err != nil) != tc.bad {
				t.Fatal(err)
			}
			p := s.Get()
			if tc.name == "partial" {
				if p.ThemeMode != "dark" || p.GlobalShortcut != "" || p.NotificationsEnabled || !p.NotifyOnApproval || p.IncludePrereleases == nil || *p.IncludePrereleases {
					t.Fatal(p)
				}
				*p.IncludePrereleases = true
			} else if p.Preferences != defaults() {
				t.Fatal(p)
			}
			if err := s.Update(func(p *Preferences) { p.ThemeMode = "light" }); err != nil {
				t.Fatal(err)
			}
			restored, err := NewService(path)
			if err != nil {
				t.Fatal(err)
			}
			got := restored.Get()
			if got.ThemeMode != "light" || (got.IncludePrereleases != nil) != (tc.name == "partial") || (got.IncludePrereleases != nil && *got.IncludePrereleases) {
				t.Fatal(got)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal(info, err)
			}
		})
	}
}

func TestUpdateFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop-prefs.json")
	s, _ := NewService(path)
	notified := false
	s.Subscribe(func(Snapshot) { notified = true })
	if err := s.Update(func(p *Preferences) { p.ThemeMode = "invalid" }); err == nil {
		t.Fatal("accepted invalid theme")
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(p *Preferences) { p.ThemeMode = "dark" }); err == nil {
		t.Fatal("rename unexpectedly succeeded")
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if notified || s.Get().Revision != 0 || s.Get().ThemeMode != "system" || err != nil || len(files) != 1 {
		t.Fatal("failed update leaked", s.Get(), files, err)
	}
}

func TestConcurrentUpdateAndUnsubscribe(t *testing.T) {
	s, _ := NewService(filepath.Join(t.TempDir(), "prefs"))
	var off func()
	off = s.Subscribe(func(p Snapshot) {
		off()
		if p.Revision != s.Get().Revision {
			t.Error("not published")
		}
		*p.IncludePrereleases = true
		if err := s.Update(func(p *Preferences) { p.NotifyOnError = false }); err != nil {
			t.Error(err)
		}
	})
	if err := s.Update(func(p *Preferences) { p.IncludePrereleases = new(bool) }); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := s.Update(func(p *Preferences) { p.GlobalShortcut += "x" }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	p := s.Get()
	if p.Revision != 12 || p.NotifyOnError || *p.IncludePrereleases || p.GlobalShortcut != defaults().GlobalShortcut+"xxxxxxxxxx" {
		t.Fatal(p)
	}
}
