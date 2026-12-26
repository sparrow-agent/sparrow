package settings

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/trust"
)

// ListTrustedDirs returns all persisted directory trust entries sorted
// stably by cleaned path ascending.
func (s *Service) ListTrustedDirs() []trust.Entry {
	if s.trustMgr == nil {
		return nil
	}
	entries := slices.Clone(s.trustMgr.List())
	slices.SortFunc(entries, func(a, b trust.Entry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return entries
}

// SetDirectoryTrust persists the trust policy for dir.
func (s *Service) SetDirectoryTrust(dir string, dec trust.Decision) error {
	if s.trustMgr == nil {
		return fmt.Errorf("settings: trust manager unavailable")
	}
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return fmt.Errorf("settings: directory path must not be empty")
	}
	return s.trustMgr.SetDecision(filepath.Clean(trimmed), dec)
}

// ForgetDirectoryTrust removes the persisted trust record for dir.
func (s *Service) ForgetDirectoryTrust(dir string) error {
	if s.trustMgr == nil {
		return fmt.Errorf("settings: trust manager unavailable")
	}
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return fmt.Errorf("settings: directory path must not be empty")
	}
	return s.trustMgr.Forget(filepath.Clean(trimmed))
}
