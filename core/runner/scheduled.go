package runner

import (
	"context"
	"errors"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/config"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

var ErrScheduledConfig = errors.New("定时任务的模型或配置已变化")

type RunResult struct {
	SessionID string
	RunID     uint64
	Outcome   RunOutcome
}

type scheduledWait struct {
	ctx             context.Context
	root            *workspace.Root
	provider, model string
	done            chan RunResult
}

// SendScheduled waits for the exact run admitted on a newly created session.
// Its cancellation only affects that stream, even if a user resumes immediately.
func (m *SessionManager) SendScheduled(ctx context.Context, id, prompt string, opts CreateOptions) (RunResult, error) {
	if opts.ExpectedRoot == nil {
		return RunResult{}, workspace.ErrRootChanged
	}
	wait := &scheduledWait{ctx, opts.ExpectedRoot, opts.Provider, opts.Model, make(chan RunResult, 1)}
	if err := m.send(ctx, id, SendRequest{Text: prompt}, wait); err != nil {
		return RunResult{}, err
	}
	return <-wait.done, nil
}

// Named credentials are resolved by the normal creation path. For unnamed
// credentials check only this provider's config or environment, never another
// model's credential reference.
func scheduledKeyAvailable(cfg config.Config, provider string) bool {
	// These SDK local routes support keyless inference.
	switch strings.ToLower(provider) {
	case "ollama", "llama.cpp", "llamacpp":
		return true
	}
	if cfg.Provider == provider && strings.TrimSpace(cfg.APIKey) != "" {
		return true
	}
	for _, row := range config.NewMemoryCredentialManager().ProviderStatuses(config.Config{Provider: provider}) {
		if row.Provider == provider {
			return row.Configured
		}
	}
	return false
}
