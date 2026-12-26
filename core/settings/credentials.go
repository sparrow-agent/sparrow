package settings

import (
	"fmt"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/config"
)

// CredentialOverview returns redacted provider readiness and named credential
// statuses. It is strictly read-only and NEVER invokes CredentialManager.Resolve
// or executes !command references.
func (s *Service) CredentialOverview() (CredentialOverview, error) {
	loaded, err := s.configStore.Load()
	if err != nil {
		return CredentialOverview{}, err
	}
	var (
		providers []config.ProviderCredentialStatus
		named     []config.CredentialStatus
	)
	if s.creds != nil {
		providers = s.creds.ProviderStatuses(loaded.Config)
		named = s.creds.List()
	} else {
		var nilCM *config.CredentialManager
		providers = nilCM.ProviderStatuses(loaded.Config)
	}
	return CredentialOverview{
		Providers:       providers,
		Named:           named,
		HasInlineAPIKey: strings.TrimSpace(loaded.Config.APIKey) != "",
	}, nil
}

// SetCredential stores a literal secret, env:VAR reference, or !command
// reference atomically in the credential manager (0o600 file permissions).
func (s *Service) SetCredential(name, value string) error {
	if s.creds == nil {
		return fmt.Errorf("settings: credential manager unavailable")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("settings: credential name must not be empty")
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("settings: credential value must not be empty")
	}
	return s.creds.Set(name, value)
}

// DeleteCredential removes a named credential entry.
func (s *Service) DeleteCredential(name string) error {
	if s.creds == nil {
		return fmt.Errorf("settings: credential manager unavailable")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("settings: credential name must not be empty")
	}
	return s.creds.Delete(name)
}

// ClearInlineAPIKey explicitly removes any legacy top-level api_key from
// config.toml and broadcasts the updated ConfigSnapshot.
func (s *Service) ClearInlineAPIKey() (ConfigSnapshot, error) {
	return s.updateConfig(func(cur *config.Config) error {
		cur.APIKey = ""
		return nil
	})
}
