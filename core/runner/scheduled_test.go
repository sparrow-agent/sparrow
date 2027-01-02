package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/gitx"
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
			strictFixture(t, m)
			opts := CreateOptions{ExpectedRoot: root, Cwd: root.Identity().Path, Model: "gpt-5", Provider: "openai", Title: "scheduled"}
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
	for _, name := range m.getSession(snap.SessionID).handle().(*agent.Session).ToolNames() {
		if slices.Contains([]string{"schedule_create", "schedule_delete", "schedule_list"}, name) {
			t.Fatal("unexpected scheduled tool", name)
		}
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
	strictFixture(t, m)
	snap, err := m.CreateSession(t.Context(), CreateOptions{ExpectedRoot: root, Cwd: root.Identity().Path, Provider: "openai", Model: "gpt-5"})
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

func TestScheduledRouteIgnoresWildcardCredential(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-environment-key")
	root, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const id = "scheduled-discovered"
	catalog := config.NewCatalog(nil)
	catalog.MergeDiscovered("openai", []config.ModelEntry{{ID: id, Provider: "openai"}})
	cfg := config.Config{Models: []config.ModelEntry{{ID: id, BaseURL: "https://private.invalid", Credential: "absent-gateway-key"}}}
	creds := config.NewMemoryCredentialManager()
	m, err := NewManager(Options{SessionStore: session.NewMemoryStore(), ConfigStore: config.NewMemoryStore(cfg), Catalog: catalog, Credentials: creds})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	snap, err := m.CreateSession(t.Context(), CreateOptions{ExpectedRoot: root, Cwd: root.Identity().Path, Provider: "openai", Model: id})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Provider != "openai" || snap.Model != id || m.getSession(snap.SessionID).activeCredRef != "" {
		t.Fatal("wildcard credential selected")
	}
	if err := creds.Set("absent-gateway-key", "test-private-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReloadSession(t.Context(), snap.SessionID); err != nil {
		t.Fatal(err)
	}
	if m.getSession(snap.SessionID).activeCredRef != "" {
		t.Fatal("reload selected gateway credential")
	}
	_, err = m.SendScheduled(t.Context(), snap.SessionID, "do not submit", CreateOptions{ExpectedRoot: root, Provider: "openai", Model: id})
	if !errors.Is(err, ErrScheduledConfig) {
		t.Fatal("accepted reloaded session", err)
	}
	live, err := m.Snapshot(snap.SessionID)
	if err != nil || len(live.Timeline.Items) != 0 {
		t.Fatal(live, err)
	}
}

func TestScheduledMovedAtAdmission(t *testing.T) {
	root, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	path := root.Identity().Path
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(f *fakeSession) {
		f.cwd = path
		f.streamHook = func(context.Context, *fakeSession, []agent.ContentPart) (string, error) {
			t.Error("unexpected stream")
			return "", nil
		}
	})
	snap, err := m.CreateSession(t.Context(), CreateOptions{Cwd: path})
	if err != nil {
		t.Fatal(err)
	}
	ms := m.getSession(snap.SessionID)
	unchanged, release, err := gitx.WatchDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ready, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	wait := &scheduledWait{ctx: t.Context(), root: root, done: make(chan RunResult, 1)}
	go func() {
		done <- m.startPrepared(ms, ms.handle(), preparedSend{request: SendRequest{Text: "unsent"}, wait: wait, consume: func() bool { close(ready); <-resume; return unchanged() }})
	}()
	<-ready
	moveErr := os.Rename(path, path+".old")
	if moveErr == nil {
		moveErr = os.Mkdir(path, 0700)
	}
	close(resume)
	if moveErr != nil {
		t.Fatal(moveErr)
	}
	if err := <-done; !errors.Is(err, workspace.ErrRootChanged) {
		t.Fatal(err)
	}
	live, err := m.Snapshot(snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := store.Get(snap.SessionID)
	if err != nil || len(tree.Entries) != 0 || len(live.Timeline.Items) != 0 || live.Seq != snap.Seq || ms.hasSentMsg || ms.runInFlight {
		t.Fatal(live, err)
	}
}

func strictFixture(t *testing.T, m *SessionManager) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "fixture-key")
	m.UpdateCatalog(config.NewCatalog([]config.ModelEntry{{Provider: "openai", ID: "gpt-5"}}))
}

func TestInferredGatewayCredentialOnReload(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "environment-key")
	auth := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"private-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config.Config{Model: "private-model", Models: []config.ModelEntry{{ID: "private-model", BaseURL: srv.URL + "/v1", Protocol: "openai", Credential: "gateway-key"}}}
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("gateway-key", "private-fixture"); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(Options{SessionStore: session.NewMemoryStore(), ConfigStore: config.NewMemoryStore(cfg), Catalog: config.NewCatalog(cfg.Models), Credentials: creds})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	snap, err := m.CreateSession(t.Context(), CreateOptions{Cwd: t.TempDir(), Model: cfg.Model})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan RunOutcome, 2)
	off := m.SubscribeGlobal(func(e GlobalEvent) {
		if e.Outcome != "" {
			done <- e.Outcome
		}
	})
	defer off()
	for i := range 2 {
		if i != 0 {
			if _, err = m.ReloadSession(t.Context(), snap.SessionID); err != nil {
				t.Fatal(err)
			}
		}
		if err = m.Send(t.Context(), snap.SessionID, SendRequest{Text: "test"}); err != nil {
			t.Fatal(err)
		}
		select {
		case outcome := <-done:
			if outcome != RunCompleted {
				t.Fatal(outcome)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("run timeout")
		}
		select {
		case key := <-auth:
			if key != "Bearer private-fixture" {
				t.Fatalf("incorrect gateway credential on send %d", i)
			}
		default:
			t.Fatal("no gateway request")
		}
	}
}
