package runner

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
)

func TestSessionManagerCustomModelInheritsTopLevelProtocol(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()

		if r.URL.Path != "/v1/responses" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
		_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"my-gateway-model\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
	}))
	defer srv.Close()

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.toml")
	cfgTOML := fmt.Sprintf(`
protocol = "openai/resp_api"
api_key = "test-key"
model = "other-model"

[[models]]
id = "other-model"
base_url = %q

[[models]]
id = "my-gateway-model"
base_url = %q
`, srv.URL+"/v1", srv.URL+"/v1")
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	cfgStore := config.NewStore(cfgPath)
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	catalog := config.NewCatalog(loaded.Config.Models)

	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      catalog,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	cwd := t.TempDir()
	ctx := context.Background()

	waitIdle := func(m *SessionManager, sid string, wantSendCount int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(paths)
			mu.Unlock()
			snap, sErr := m.Snapshot(sid)
			if sErr == nil && snap.Status.State == StateIdle && n >= wantSendCount {
				if snap.Status.LastError != "" {
					t.Fatalf("unexpected run error for %s: %s", sid, snap.Status.LastError)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		snap, _ := m.Snapshot(sid)
		t.Fatalf("timed out waiting for idle with %d requests; paths=%v snap=%+v", wantSendCount, paths, snap)
	}

	// 1. Cold CreateSession with custom model omitting provider & protocol.
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: cwd, Model: "my-gateway-model"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "turn 1"}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	waitIdle(mgr, snap.SessionID, 1)

	// 2. Hot-switch away and back WITHOUT WithModelBaseURL (matching ComposerState.ApplySelectedModel).
	if err := mgr.SetModel(ctx, snap.SessionID, "other-model"); err != nil {
		t.Fatalf("SetModel other-model: %v", err)
	}
	if err := mgr.SetModel(ctx, snap.SessionID, "my-gateway-model"); err != nil {
		t.Fatalf("SetModel my-gateway-model: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "turn 2"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	waitIdle(mgr, snap.SessionID, 2)

	// 3. Close and Resume with a fresh SessionManager.
	if err := mgr.Close(ctx); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	mgr2, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      catalog,
	})
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	defer func() { _ = mgr2.Close(ctx) }()

	if _, err := mgr2.OpenSession(ctx, snap.SessionID, OpenOptions{}); err != nil {
		t.Fatalf("OpenSession (resume): %v", err)
	}
	if err := mgr2.Send(ctx, snap.SessionID, SendRequest{Text: "turn 3"}); err != nil {
		t.Fatalf("Send 3: %v", err)
	}
	waitIdle(mgr2, snap.SessionID, 3)

	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	if len(gotPaths) != 3 {
		t.Fatalf("expected 3 HTTP requests, got %d: %v", len(gotPaths), gotPaths)
	}
	for i, p := range gotPaths {
		if p != "POST /v1/responses" {
			t.Fatalf("request %d = %q, want POST /v1/responses (all=%v)", i, p, gotPaths)
		}
	}
}

func TestUpdateCatalogAtRevisionIgnoresStale(t *testing.T) {
	store := session.NewMemoryStore()
	m, err := NewManager(Options{SessionStore: store, Catalog: config.NewCatalog(nil)})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() { _ = m.Close(context.Background()) }()

	catB := config.NewCatalog([]config.ModelEntry{{ID: "model-b", Provider: "openai", ContextWindow: config.IntVal(200000)}})
	catA := config.NewCatalog([]config.ModelEntry{{ID: "model-a", Provider: "openai", ContextWindow: config.IntVal(100000)}})

	m.UpdateCatalogAtRevision(catB, 2)
	m.UpdateCatalogAtRevision(catA, 1) // stale revision must be ignored

	if got := m.lookupContextWindow("openai", "model-b"); got != 200000 {
		t.Fatalf("expected catalog to stay on rev 2 (model-b window 200000), got %d", got)
	}
	if got := m.lookupContextWindow("openai", "model-a"); got != 0 {
		t.Fatalf("stale rev 1 leaked into catalog: model-a window=%d", got)
	}
}

func TestSessionManagerHotAddedModelRoutesToNewEndpoint(t *testing.T) {
	var (
		mu   sync.Mutex
		hits []string
	)
	makeServer := func(tag, modelID string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits = append(hits, tag)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n", modelID)
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1}}\n\n", modelID)
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		}))
	}
	srvA := makeServer("A", "model-a")
	defer srvA.Close()
	srvB := makeServer("B", "model-b")
	defer srvB.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgA := fmt.Sprintf(`
protocol = "openai"
api_key = "test-key"
model = "model-a"
provider = "openai"

[[models]]
id = "model-a"
provider = "openai"
base_url = %q
`, srvA.URL+"/v1")
	if err := os.WriteFile(cfgPath, []byte(cfgA), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	cfgStore := config.NewStore(cfgPath)
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	waitHits := func(sid string, want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(hits)
			mu.Unlock()
			snap, err := mgr.Snapshot(sid)
			if err == nil && snap.Status.State == StateIdle && n >= want {
				if snap.Status.LastError != "" {
					t.Fatalf("unexpected run error: %s", snap.Status.LastError)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d hits; hits=%v", want, hits)
	}

	ctx := context.Background()
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "model-a", Provider: "openai"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "turn A"}); err != nil {
		t.Fatalf("Send A: %v", err)
	}
	waitHits(snap.SessionID, 1)

	// Hot-add model-b pointing at srvB while session remains open & idle.
	if _, err := cfgStore.Update(func(c *config.Config) error {
		c.Models = append(c.Models, config.ModelEntry{
			ID:       "model-b",
			Provider: "openai",
			BaseURL:  srvB.URL + "/v1",
		})
		return nil
	}); err != nil {
		t.Fatalf("update config: %v", err)
	}
	updated, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr.UpdateCatalogAtRevision(config.NewCatalog(updated.Config.Models), 1)

	if err := mgr.SetModel(ctx, snap.SessionID, "model-b", agent.WithModelProvider("openai")); err != nil {
		t.Fatalf("SetModel model-b: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "turn B"}); err != nil {
		t.Fatalf("Send B: %v", err)
	}
	waitHits(snap.SessionID, 2)

	mu.Lock()
	got := append([]string(nil), hits...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "A" || got[1] != "B" {
		t.Fatalf("expected requests routed [A B], got %v", got)
	}
}
