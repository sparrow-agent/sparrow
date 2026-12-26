package settings

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/config"
)

var errNoBindChange = errors.New("no credential binding change")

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
// reference atomically in the credential manager (0o600 file permissions) and
// broadcasts a new config revision so open runtime handles refresh on rotation.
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
	if err := s.creds.Set(name, value); err != nil {
		return err
	}
	s.emitCredentialsChanged()
	return nil
}

// DeleteCredential removes a named credential entry and broadcasts a new
// config revision so open runtime handles drop deleted credentials.
func (s *Service) DeleteCredential(name string) error {
	if s.creds == nil {
		return fmt.Errorf("settings: credential manager unavailable")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("settings: credential name must not be empty")
	}
	if err := s.creds.Delete(name); err != nil {
		return err
	}
	s.emitCredentialsChanged()
	return nil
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
// (or when default routing is genuinely empty or resolves unambiguously to
// provider). It never overwrites a different active provider, an implicit
// model/custom-endpoint default route, or models with an existing credential.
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
		topModel := strings.TrimSpace(cur.Model)
		hasModels := len(cur.Models) > 0
		hasCustomEndpoint := strings.TrimSpace(cur.BaseURL) != "" || strings.TrimSpace(cur.Protocol) != ""
		if strings.EqualFold(topProv, prov) {
			cur.Credential = cred
			bound = true
		} else if topProv == "" && !bound {
			switch {
			case topModel == "" && !hasModels && !hasCustomEndpoint:
				// Truly empty default config with no implicit first [[models]] entry.
				cur.Provider = prov
				cur.Credential = cred
				bound = true
			case topModel != "" && !hasCustomEndpoint:
				// Only infer Provider when cur.Model resolves unambiguously to prov.
				if inferred := inferModelProvider(*cur, topModel); inferred != "" && strings.EqualFold(inferred, prov) {
					cur.Provider = prov
					cur.Credential = cred
					bound = true
				}
			}
		}
		if !bound {
			return errNoBindChange
		}
		return nil
	})
	if errors.Is(err, errNoBindChange) {
		curSnap, loadErr := s.Load()
		return curSnap, false, loadErr
	}
	return snap, bound, err
}

func inferModelProvider(cfg config.Config, modelID string) string {
	trimmed := strings.TrimSpace(modelID)
	if trimmed == "" {
		return ""
	}
	matchedProv := ""
	for _, m := range cfg.Models {
		if strings.TrimSpace(m.ID) != trimmed {
			continue
		}
		p := strings.TrimSpace(m.Provider)
		if p == "" {
			return ""
		}
		if matchedProv != "" && !strings.EqualFold(matchedProv, p) {
			return ""
		}
		matchedProv = p
	}
	if matchedProv != "" {
		return matchedProv
	}
	cat := config.NewCatalog(cfg.Models)
	if entry, ok := cat.Lookup("", trimmed); ok {
		return strings.TrimSpace(entry.Provider)
	}
	return ""
}
