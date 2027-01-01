package schedule

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow/core/runner"
)

type testSessions struct {
	create func(runner.CreateOptions) (*runner.SessionSnapshot, error)
	send   func(context.Context, string, string) (runner.RunResult, error)
}

func (f testSessions) CreateSession(_ context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
	return f.create(opts)
}
func (f testSessions) SendScheduled(ctx context.Context, id, text string, _ runner.CreateOptions) (runner.RunResult, error) {
	return f.send(ctx, id, text)
}

func TestSessionHistory(t *testing.T) {
	for _, tc := range []struct {
		name               string
		createErr, sendErr error
		result             runner.RunOutcome
		want               error
	}{
		{"create", errors.New("private"), nil, "", ErrCreate},
		{"invalid", runner.ErrScheduledConfig, nil, "", ErrConfig},
		{"submission", nil, errors.New("private"), "", ErrExecution},
		{"rejected", nil, runner.ErrScheduledConfig, "", ErrConfig},
		{"admitted failure", nil, nil, runner.RunFailed, ErrExecution},
		{"abort", nil, nil, runner.RunAborted, ErrAborted},
		{"completed", nil, nil, runner.RunCompleted, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c, _ := setup(t, nil)
			var notices []string
			s.OnStartFailure(func(id string) { notices = append(notices, id) })
			s.execute = SessionExecutor(testSessions{
				create: func(opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
					if !strings.Contains(opts.Title, c.Name) || !strings.Contains(opts.Title, epoch.Local().Format("15:04:05")) || opts.Cwd != c.Directory.Path || opts.ExpectedRoot == nil {
						t.Fatal(opts)
					}
					if tc.createErr != nil {
						return nil, tc.createErr
					}
					return &runner.SessionSnapshot{SessionID: "fresh", Cwd: opts.Cwd, Model: opts.Model, Provider: opts.Provider}, nil
				},
				send: func(_ context.Context, id, text string) (runner.RunResult, error) {
					if id != "fresh" || text != c.Prompt {
						t.Fatal(id, text)
					}
					return runner.RunResult{SessionID: id, RunID: 1, Outcome: tc.result}, tc.sendErr
				},
			})
			j, err := s.Create(c)
			check(t, err)
			if err = s.RunNow(t.Context(), j.ID); err != tc.want {
				t.Fatal(err)
			}
			if tc.createErr != nil || tc.sendErr != nil {
				if len(notices) != 1 || notices[0] != j.ID {
					t.Fatal("missing admission failure", notices)
				}
			} else if len(notices) != 0 {
				t.Fatal("duplicate result", notices)
			}
			got, err := s.Get(j.ID)
			check(t, err)
			if len(got.History) != 1 || (got.History[0].SessionID == "fresh") != (tc.createErr == nil) || tc.want != nil && got.History[0].Error != tc.want.Error() {
				t.Fatal(got)
			}
		})
	}
}

func TestIndependentSessions(t *testing.T) {
	started := make(chan string, 2)
	s, c, _ := setup(t, SessionExecutor(testSessions{
		create: func(opts runner.CreateOptions) (*runner.SessionSnapshot, error) {
			return &runner.SessionSnapshot{SessionID: opts.Title, Cwd: opts.Cwd, Model: opts.Model, Provider: opts.Provider}, nil
		},
		send: func(ctx context.Context, id, text string) (runner.RunResult, error) {
			started <- id
			<-ctx.Done()
			return runner.RunResult{}, ctx.Err()
		},
	}))
	done := make(chan error, 2)
	var ids []string
	for _, name := range []string{"one", "two"} {
		c.Name = name
		j, err := s.Create(c)
		check(t, err)
		ids = append(ids, j.ID)
		go func() { done <- s.RunNow(t.Context(), j.ID) }()
	}
	for range ids {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("serialized unrelated tasks")
		}
	}
	for _, id := range ids {
		if s.RunNow(t.Context(), id) != ErrBusy {
			t.Fatal("duplicate")
		}
		check(t, s.Abort(id))
		if err := <-done; err != ErrAborted {
			t.Fatal(err)
		}
	}
}
