package schedule

import (
	"context"
	"errors"
	"fmt"

	"github.com/sparrow-agent/sparrow/core/runner"
)

var (
	ErrConfig = errors.New("请检查任务模型、提供商和凭证")
	ErrCreate = errors.New("无法创建任务会话")
)

type Sessions interface {
	CreateSession(context.Context, runner.CreateOptions) (*runner.SessionSnapshot, error)
	SendScheduled(context.Context, string, string, runner.CreateOptions) (runner.RunResult, error)
}

// SessionExecutor uses a fresh session for each attempt and retains its ID
// even if submission fails or the user aborts from the session window.
func SessionExecutor(m Sessions) Executor {
	return func(ctx context.Context, run Invocation) (string, error) {
		opts := runner.CreateOptions{ExpectedRoot: run.Root, Cwd: run.Directory.Path, Provider: run.Provider, Model: run.Model, Title: fmt.Sprintf("%s · %s", run.Name, run.StartedAt.Local().Format("2006-01-02 15:04:05 MST"))}
		snap, err := m.CreateSession(ctx, opts)
		if err != nil {
			if errors.Is(err, runner.ErrScheduledConfig) {
				return "", ErrConfig
			}
			if run.Root.Validate() != nil {
				return "", ErrDirectory
			}
			if errors.Is(err, context.Canceled) {
				return "", err
			}
			return "", ErrCreate
		}
		id := snap.SessionID
		if run.bind != nil {
			if err := run.bind(id); err != nil {
				return id, err
			}
		}
		if snap.Cwd != opts.Cwd || run.Root.Validate() != nil {
			return id, ErrDirectory
		}
		if snap.Model != opts.Model || snap.Provider != opts.Provider {
			return id, ErrConfig
		}
		result, err := m.SendScheduled(ctx, id, run.Prompt, opts)
		if errors.Is(err, runner.ErrScheduledConfig) {
			return id, ErrConfig
		}
		if err != nil {
			return id, err
		}
		if result.SessionID != id || result.RunID == 0 {
			return id, ErrExecution
		}
		if run.reported != nil {
			run.reported()
		}
		switch result.Outcome {
		case runner.RunCompleted:
			return id, nil
		case runner.RunAborted:
			return id, ErrAborted
		default:
			return id, ErrExecution
		}
	}
}
