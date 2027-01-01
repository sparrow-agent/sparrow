package runner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

func TestScheduledWait(t *testing.T) {
	const prompt = "/command @missing.txt\nexact"
	for _, want := range []RunOutcome{RunCompleted, RunFailed, RunAborted} {
		t.Run(string(want), func(t *testing.T) {
			root, err := workspace.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			m := newTestManager(t, session.NewMemoryStore(), trust.NewMemoryManager(), time.Now, func(f *fakeSession) {
				f.cwd = root.Identity().Path
				f.streamHook = func(runCtx context.Context, _ *fakeSession, parts []agent.ContentPart) (string, error) {
					if len(parts) != 1 || parts[0].Text != prompt {
						t.Errorf("expanded prompt: %v", parts)
					}
					switch want {
					case RunAborted:
						cancel()
						<-runCtx.Done()
						return "", runCtx.Err()
					case RunFailed:
						return "", errors.New("failed")
					}
					return "ok", nil
				}
			})
			opts := CreateOptions{Cwd: root.Identity().Path, Model: "gpt-5", Provider: "openai", Title: "scheduled"}
			snap, err := m.CreateSession(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			opts.ExpectedRoot = root
			result, err := m.SendScheduled(ctx, snap.SessionID, prompt, opts)
			if err != nil || result.SessionID != snap.SessionID || result.RunID == 0 || result.Outcome != want {
				t.Fatal(result, err)
			}
			if _, err = m.SendScheduled(t.Context(), snap.SessionID, prompt, opts); err != ErrScheduledConfig {
				t.Fatal("reused session", err)
			}
		})
	}
}

func TestStrictScheduledCreation(t *testing.T) {
	root, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	opts := CreateOptions{ExpectedRoot: root, Cwd: root.Identity().Path, Model: "gpt-4o-mini", Provider: "openai", Title: "scheduled"}
	creds := config.NewMemoryCredentialManager()
	cfg := config.Config{Models: []config.ModelEntry{{ID: opts.Model, Provider: opts.Provider}}, Provider: "openai", Credential: "test-scheduled"}
	m, err := NewManager(Options{SessionStore: session.NewMemoryStore(), ConfigStore: config.NewMemoryStore(cfg), Catalog: config.NewCatalog(nil), Credentials: creds})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	if _, err = m.CreateSession(t.Context(), opts); !errors.Is(err, ErrScheduledConfig) {
		t.Fatal("missing credential", err)
	}
	if err = creds.Set("test-scheduled", "test-key"); err != nil {
		t.Fatal(err)
	}
	wrong := opts
	wrong.Provider = "unknown"
	if _, err = m.CreateSession(t.Context(), wrong); !errors.Is(err, ErrScheduledConfig) {
		t.Fatal("provider fallback", err)
	}
	snap, err := m.CreateSession(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Cwd != opts.Cwd || snap.Provider != opts.Provider || snap.Model != opts.Model {
		t.Fatal(snap)
	}
	if exists, err := m.SessionStored(snap.SessionID); err != nil || !exists {
		t.Fatal(exists, err)
	}
}

func TestScheduledResultSurvivesImmediateContinuation(t *testing.T) {
	root, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	m := newTestManager(t, session.NewMemoryStore(), trust.NewMemoryManager(), time.Now, func(f *fakeSession) {
		f.cwd = root.Identity().Path
		f.streamHook = func(ctx context.Context, _ *fakeSession, parts []agent.ContentPart) (string, error) {
			if parts[0].Text == "next" {
				return "", errors.New("later failure")
			}
			return "ok", nil
		}
	})
	snap, err := m.CreateSession(t.Context(), CreateOptions{Cwd: root.Identity().Path})
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan GlobalEvent, 2)
	unsub := m.SubscribeGlobal(func(e GlobalEvent) {
		if e.Outcome == "" {
			return
		}
		events <- e
		if e.Outcome == RunCompleted {
			if err := m.Send(t.Context(), snap.SessionID, SendRequest{Text: "next"}); err != nil {
				t.Error(err)
			}
		}
	})
	defer unsub()
	got, err := m.SendScheduled(t.Context(), snap.SessionID, "first", CreateOptions{ExpectedRoot: root, Provider: snap.Provider, Model: snap.Model})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []RunOutcome{RunCompleted, RunFailed} {
		select {
		case e := <-events:
			if e.Outcome != want || (e.RunID == got.RunID) != (want == RunCompleted) || got.Outcome != RunCompleted {
				t.Fatal(e, got)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing outcome")
		}
	}
}
