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

// BindProviderCredential binds credName to unbound [[models]] entries for
// provider and to top-level cfg.Credential when cfg.Provider matches provider
// (or when cfg.Provider is empty and no models were bound). It never overwrites
// a different active provider or models that already specify a credential ref.
// It returns (snapshot, bound, error).
func (s *Service) BindProviderCredential(provider, credName string) (ConfigSnapshot, bool, error) {
	prov := strings.TrimSpace(provider)
	cred := strings.TrimSpace(credName)
	if prov == "" {
		return ConfigSnapshot{}, false, fmt.Errorf("settings: provider must not be empty")
	}
	if cred == "" {
		return ConfigSnapshot{}, false, fmt.Errorf("settings: credential name must not be empty")
	}

	bound := false
	snap, err := s.updateConfig(func(cur *config.Config) error {
		for i := range cur.Models {
			if strings.EqualFold(strings.TrimSpace(cur.Models[i].Provider), prov) &&
				strings.TrimSpace(cur.Models[i].Credential) == "" {
				cur.Models[i].Credential = cred
				bound = true
			}
		}
		topProv := strings.TrimSpace(cur.Provider)
		if strings.EqualFold(topProv, prov) {
			cur.Credential = cred
			bound = true
		} else if topProv == "" && !bound {
			cur.Provider = prov
			cur.Credential = cred
			bound = true
		}
		return nil
	})
	return snap, bound, err
}
