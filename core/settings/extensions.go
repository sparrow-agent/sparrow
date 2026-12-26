package settings

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/config"
)

// ListExtensions discovers skills, prompt templates, and static plugins.
// Project-local .sparrow/skills and .sparrow/prompts are scanned ONLY when
// activeCwd is trusted by trustMgr.
func (s *Service) ListExtensions(activeCwd string) (ExtensionsSnapshot, error) {
	loaded, err := s.configStore.Load()
	if err != nil {
		return ExtensionsSnapshot{}, err
	}

	trimmedCwd := strings.TrimSpace(activeCwd)
	scanCwd := ""
	skipped := false
	if trimmedCwd != "" {
		if s.trustMgr != nil && s.trustMgr.IsTrusted(trimmedCwd) {
			scanCwd = trimmedCwd
		} else {
			skipped = true
		}
	}

	skills, skillWarns := config.ListSkills(config.ListSkillsOptions{
		WorkingDir:        scanCwd,
		ExtraDirs:         s.extraSkillDirs,
		IncludeDisabled:   true,
		BootstrapBuiltins: false,
	})
	tplRes := config.ListTemplates(config.ListTemplatesOptions{
		WorkingDir:    scanCwd,
		SettingsPaths: loaded.Config.Prompts,
	})
	plugins, pluginWarns := config.ListPlugins(config.ListPluginsOptions{
		PluginsDir:      s.pluginsDir,
		DisabledPlugins: loaded.Config.DisabledPlugins,
	})

	warnings := make([]config.ResourceWarning, 0, len(skillWarns)+len(tplRes.Warnings)+len(pluginWarns))
	warnings = append(warnings, skillWarns...)
	warnings = append(warnings, tplRes.Warnings...)
	warnings = append(warnings, pluginWarns...)

	return ExtensionsSnapshot{
		ActiveCwd:           trimmedCwd,
		ProjectTrustSkipped: skipped,
		Skills:              skills,
		Templates:           tplRes.Templates,
		ShadowedTemplates:   tplRes.Shadowed,
		Plugins:             plugins,
		Warnings:            warnings,
	}, nil
}

// LoadSkillDetail lazily reads a skill's markdown body on demand.
func (s *Service) LoadSkillDetail(skillPath string) (config.SkillDetail, error) {
	trimmed := strings.TrimSpace(skillPath)
	if trimmed == "" {
		return config.SkillDetail{}, fmt.Errorf("settings: skill path must not be empty")
	}
	return config.LoadSkillBody(trimmed)
}

// LoadTemplateBody lazily reads a prompt template body on demand.
func (s *Service) LoadTemplateBody(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", fmt.Errorf("settings: template path must not be empty")
	}
	return config.LoadTemplateBody(trimmed)
}

// SetPluginEnabled atomically toggles a plugin entry in Config.DisabledPlugins
// and broadcasts a ChangeEvent.
func (s *Service) SetPluginEnabled(nameOrPath string, enabled bool) (ConfigSnapshot, error) {
	target := strings.TrimSpace(nameOrPath)
	if target == "" {
		return ConfigSnapshot{}, fmt.Errorf("settings: plugin name or path must not be empty")
	}
	return s.updateConfig(func(cur *config.Config) error {
		if enabled {
			filtered := make([]string, 0, len(cur.DisabledPlugins))
			for _, entry := range cur.DisabledPlugins {
				if matchesPluginDisabled(entry, target) {
					continue
				}
				filtered = append(filtered, entry)
			}
			cur.DisabledPlugins = filtered
			return nil
		}
		for _, entry := range cur.DisabledPlugins {
			if matchesPluginDisabled(entry, target) {
				return nil
			}
		}
		cur.DisabledPlugins = append(cur.DisabledPlugins, target)
		return nil
	})
}

// ProbePlugin inspects a single plugin manifest under a bounded timeout.
func (s *Service) ProbePlugin(ctx context.Context, pluginPath string) (config.PluginDetail, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(pluginPath)
	if trimmed == "" {
		return config.PluginDetail{}, fmt.Errorf("settings: plugin path must not be empty")
	}
	return s.probeFunc(ctx, trimmed)
}

func matchesPluginDisabled(entry, target string) bool {
	e := strings.TrimSpace(entry)
	if e == "" {
		return false
	}
	if e == target {
		return true
	}
	cleanE := filepath.Clean(e)
	cleanT := filepath.Clean(target)
	if cleanE == cleanT {
		return true
	}
	baseT := filepath.Base(cleanT)
	if baseT != "" && baseT != "." && baseT != string(filepath.Separator) {
		if e == baseT || filepath.Base(cleanE) == baseT {
			return true
		}
	}
	return false
}
