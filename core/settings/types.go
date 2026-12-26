// Package settings provides UI-agnostic configuration management, redacted
// credential administration, directory trust CRUD, and trust-aware extension
// discovery for sparrow desktop hosts.
package settings

import (
	"context"

	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
)

// Options configures a settings Service.
type Options struct {
	ConfigStore *config.Store
	Credentials *config.CredentialManager
	TrustMgr    *trust.Manager

	// Optional path overrides (empty uses sparrow-agent defaults under $SPARROW_HOME).
	PluginsDir     string
	ExtraSkillDirs []string

	// Optional test injections (nil defaults to config.DiscoverModels / config.ProbePlugin).
	DiscoverFunc func(ctx context.Context, req config.DiscoverRequest, creds *config.CredentialManager) ([]config.ModelEntry, error)
	ProbeFunc    func(ctx context.Context, pluginPath string) (config.PluginDetail, error)
}

// ConfigSnapshot is a sanitized snapshot of persisted config, diagnostics, and
// the rebuilt model catalog. Config.APIKey is always cleared before returning.
type ConfigSnapshot struct {
	Revision        uint64              `json:"revision,omitempty"`
	Config          config.Config       `json:"config"`
	Diagnostics     []config.Diagnostic `json:"diagnostics,omitempty"`
	Catalog         *config.Catalog     `json:"-"`
	ConfigPath      string              `json:"configPath,omitempty"`
	HasInlineAPIKey bool                `json:"hasInlineApiKey"`
}

// ChangeEvent notifies subscribers whenever config.toml is successfully updated.
type ChangeEvent struct {
	Snapshot ConfigSnapshot
}

// CredentialOverview aggregates redacted provider and named credential statuses.
// It never exposes plaintext secret values or triggers !command execution.
type CredentialOverview struct {
	Providers       []config.ProviderCredentialStatus `json:"providers"`
	Named           []config.CredentialStatus         `json:"named"`
	HasInlineAPIKey bool                              `json:"hasInlineApiKey"`
}

// ExtensionsSnapshot bundles trust-gated skills, prompt templates, and static
// plugin metadata alongside non-fatal discovery warnings.
type ExtensionsSnapshot struct {
	ActiveCwd           string                    `json:"activeCwd,omitempty"`
	ProjectTrustSkipped bool                      `json:"projectTrustSkipped"`
	Skills              []config.SkillSummary     `json:"skills"`
	Templates           []config.TemplateSummary  `json:"templates"`
	ShadowedTemplates   []config.ShadowedResource `json:"shadowedTemplates,omitempty"`
	Plugins             []config.PluginSummary    `json:"plugins"`
	Warnings            []config.ResourceWarning  `json:"warnings,omitempty"`
}
