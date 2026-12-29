package state

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
)

var defaultNames = [6]string{"模型", "思考等级", "服务商", "协议", "连接地址", "凭证引用"}

func (s *SettingsState) defaultFields() [6]*ui.Signal[string] {
	return [6]*ui.Signal[string]{s.DefaultModel, s.DefaultThinking, s.DefaultProvider, s.DefaultProtocol, s.DefaultBaseURL, s.DefaultCredential}
}

func savedDefaults(cfg config.Config) [6]string {
	values := [6]string{cfg.Model, cfg.ThinkingLevel, cfg.Provider, cfg.Protocol, cfg.BaseURL, cfg.Credential}
	for i, v := range values {
		values[i] = strings.TrimSpace(v)
	}
	if values[1] == "" {
		values[1] = "off"
	}
	return values
}

// mergeDefaults rebases only fields the user edited. During a defaults save,
// its submitted values are the baseline for edits made while IO was in flight.
func (s *SettingsState) mergeDefaults(cfg config.Config) {
	old := savedDefaults(s.ConfigSnap.Peek().Config)
	if s.submitted != nil {
		old = *s.submitted
	}
	incoming := savedDefaults(cfg)
	conflicts := s.conflicts.Peek()
	for i, field := range s.defaultFields() {
		draft := strings.TrimSpace(field.Peek())
		switch {
		case draft == old[i] || draft == incoming[i]:
			field.Set(incoming[i])
			conflicts[i] = false
		case s.DefaultsReady.Peek() && incoming[i] != old[i]:
			conflicts[i] = true
		}
	}
	s.conflicts.Set(conflicts)
}

// ConflictNames identifies affected fields without revealing their values.
func (s *SettingsState) ConflictNames() string {
	var names []string
	saved := savedDefaults(s.ConfigSnap.Get().Config)
	fields := s.defaultFields()
	for i, conflict := range s.conflicts.Get() {
		if conflict && strings.TrimSpace(fields[i].Get()) != saved[i] {
			names = append(names, defaultNames[i])
		}
	}
	return strings.Join(names, "、")
}

func (s *SettingsState) ResolveDefaultsConflict(keepDraft bool) {
	if !keepDraft {
		saved := savedDefaults(s.ConfigSnap.Peek().Config)
		fields := s.defaultFields()
		for i, conflict := range s.conflicts.Peek() {
			if conflict {
				fields[i].Set(saved[i])
			}
		}
	}
	s.conflicts.Set([6]bool{})
}

func (s *SettingsState) DefaultsSaveDisabled() bool {
	return s.Saving.Get() || !s.DefaultsReady.Get() || s.ConflictNames() != ""
}
