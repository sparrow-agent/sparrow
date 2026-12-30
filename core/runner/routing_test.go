package runner

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	live, err := mgr.Snapshot(snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}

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

	reopened, err := mgr2.OpenSession(ctx, snap.SessionID, OpenOptions{})
	if err != nil {
		t.Fatalf("OpenSession (resume): %v", err)
	}
	assertResumedPromptPairs(t, live, reopened)

	// Exercise actual SDK persistence of the two user text parts.
	const third = `turn 3 @"中文 文件.md"`
	if err := os.WriteFile(filepath.Join(cwd, "中文 文件.md"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := mgr2.Send(ctx, snap.SessionID, SendRequest{Text: third}); err != nil {
		t.Fatalf("Send 3: %v", err)
	}
	waitIdle(mgr2, snap.SessionID, 3)
	reloaded, err := mgr2.ReloadSession(ctx, snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	items := reloaded.Timeline.Items
	if len(items) != 6 || items[4].User == nil {
		t.Fatalf("missing third user message after reload: %d rows", len(items))
	}
	user := items[4].User
	history := SendRequest{Text: user.Text, ReferenceHint: user.ReferenceHint}
	if !strings.Contains(user.ReferenceHint, "- file: 中文 文件.md") || history.EditableText() != third {
		t.Fatalf("lost reference boundary: %+v", user)
	}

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

// Both SDK runs start at turn-1/msg-1 and return the same text. Each live
// reply must still target its own persisted entry after resume.
func assertResumedPromptPairs(t *testing.T, live, reopened *SessionSnapshot) {
	t.Helper()
	rows, replay := live.Timeline.Items, reopened.Timeline.Items
	if len(rows) != 4 || len(replay) != 4 {
		t.Fatalf("expected two prompt/reply pairs, got %d live and %d replayed rows", len(rows), len(replay))
	}
	for i, row := range rows {
		want := replay[i]
		if row.Kind != want.Kind || row.EntryID == "" || row.EntryID != want.EntryID || row.ParentEntryID != want.ParentEntryID {
			t.Fatalf("row %d binding differs: live=%+v replay=%+v", i, row, want)
		}
	}
	if rows[1].EntryID == rows[3].EntryID {
		t.Fatal("identical replies share a persisted entry")
	}
	for i, prompt := range []string{"turn 1", "turn 2"} {
		for _, snap := range []*SessionSnapshot{live, reopened} {
			user, reply := snap.Timeline.Items[2*i].User, snap.Timeline.Items[2*i+1].Assistant
			if user == nil || user.Text != prompt || reply == nil || reply.Text != "ok" {
				t.Fatalf("expected %q followed by ok, got %+v and %+v", prompt, user, reply)
			}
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

func TestSessionManagerHotConfigRefreshOnEditBranchSummaryAndCompact(t *testing.T) {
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
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"reply from %s\"},\"finish_reason\":null}]}\n\n", modelID, tag)
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n", modelID)
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		}))
	}
	srvA := makeServer("A", "model-x")
	defer srvA.Close()
	srvB := makeServer("B", "model-x")
	defer srvB.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	writeCfg := func(baseURL string) {
		toml := fmt.Sprintf(`
protocol = "openai"
api_key = "test-key"
model = "model-x"
provider = "openai"

[[models]]
id = "model-x"
provider = "openai"
base_url = %q
`, baseURL)
		if err := os.WriteFile(cfgPath, []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeCfg(srvA.URL + "/v1")

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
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
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	waitIdleHits := func(sid string, want int) {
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
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "model-x", Provider: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "turn 1 on A"}); err != nil {
		t.Fatal(err)
	}
	waitIdleHits(snap.SessionID, 1)

	// Find first user entry ID and current leaf ID.
	tr, err := store.Get(snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	var firstUserID string
	for _, e := range tr.Entries {
		if e.Type == session.EntryTypeMessage && e.Message != nil && e.Message.Role == session.RoleUser {
			firstUserID = e.ID
			break
		}
	}
	if firstUserID == "" {
		t.Fatal("missing first user entry")
	}
	oldLeaf := tr.Entries[len(tr.Entries)-1].ID

	// Hot-switch model-x endpoint from srvA to srvB WITHOUT ordinary Send.
	writeCfg(srvB.URL + "/v1")
	updated, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr.UpdateCatalogAtRevision(config.NewCatalog(updated.Config.Models), 1)

	// 1. Direct EditFromEntry must hit srvB.
	if err := mgr.EditFromEntry(ctx, snap.SessionID, firstUserID, SendRequest{Text: "edited turn on B"}, false); err != nil {
		t.Fatalf("EditFromEntry: %v", err)
	}
	waitIdleHits(snap.SessionID, 2)

	mu.Lock()
	if hits[1] != "B" {
		mu.Unlock()
		t.Fatalf("EditFromEntry routed to %q, want B (all=%v)", hits[1], hits)
	}
	mu.Unlock()

	// 2. Direct SwitchBranch(withSummary=true) after bumping endpoint again must use refreshed handle.
	hitsBeforeSwitch := len(hits)
	if _, err := mgr.SwitchBranch(ctx, snap.SessionID, oldLeaf, true); err != nil {
		t.Fatalf("SwitchBranch withSummary: %v", err)
	}
	mu.Lock()
	switchHits := append([]string(nil), hits[hitsBeforeSwitch:]...)
	mu.Unlock()
	for _, h := range switchHits {
		if h != "B" {
			t.Fatalf("SwitchBranch summary routed to %q, want B (switchHits=%v)", h, switchHits)
		}
	}

	// 3. Direct Compact must also hit srvB (never srvA).
	hitsBeforeCompact := len(hits)
	_, _ = mgr.Compact(ctx, snap.SessionID, "summarize")
	mu.Lock()
	compactHits := append([]string(nil), hits[hitsBeforeCompact:]...)
	mu.Unlock()
	for _, h := range compactHits {
		if h != "B" {
			t.Fatalf("Compact routed to %q, want B (compactHits=%v)", h, compactHits)
		}
	}
}

func TestSessionManagerNamedCredentialHTTPAuthAndRotation(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")

	var (
		mu      sync.Mutex
		authLog []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authLog = append(authLog, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgTOML := fmt.Sprintf(`
protocol = "openai"
model = "model-a"
provider = "openai"

[[models]]
id = "model-a"
provider = "openai"
base_url = %q
credential = "cred_a"

[[models]]
id = "model-b"
provider = "openai"
base_url = %q
credential = "cred_b"

[[models]]
id = "model-c"
provider = "openai"
base_url = %q
`, srv.URL+"/v1", srv.URL+"/v1", srv.URL+"/v1")
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfgStore := config.NewStore(cfgPath)
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("cred_a", "sk-named-A"); err != nil {
		t.Fatal(err)
	}
	if err := creds.Set("cred_b", "sk-named-B"); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
		Credentials:  creds,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	waitAuth := func(sid string, want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(authLog)
			mu.Unlock()
			snap, err := mgr.Snapshot(sid)
			if err == nil && snap.Status.State == StateIdle && n >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d auth requests; authLog=%v", want, authLog)
	}

	ctx := context.Background()
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "model-a", Provider: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "1"}); err != nil {
		t.Fatal(err)
	}
	waitAuth(snap.SessionID, 1)

	// Switch to model-b (different named credential on same provider).
	if err := mgr.SetModel(ctx, snap.SessionID, "model-b", agent.WithModelProvider("openai")); err != nil {
		t.Fatalf("SetModel model-b: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "2"}); err != nil {
		t.Fatal(err)
	}
	waitAuth(snap.SessionID, 2)

	// Switch to model-c (same provider, NO named credential): must NOT leak cred_b or cred_a.
	if err := mgr.SetModel(ctx, snap.SessionID, "model-c", agent.WithModelProvider("openai")); err != nil {
		t.Fatalf("SetModel model-c: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "3"}); err != nil {
		t.Fatal(err)
	}
	waitIdleC := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitIdleC) {
		s, err := mgr.Snapshot(snap.SessionID)
		if err == nil && s.Status.State == StateIdle && s.Status.LastError != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	afterC := append([]string(nil), authLog...)
	mu.Unlock()
	if len(afterC) != 2 {
		t.Fatalf("expected model-c without credential to send no authenticated request (got authLog=%v)", afterC)
	}

	// Rotate cred_a and bump revision, then switch back to model-a -> uses rotated key.
	if err := creds.Set("cred_a", "sk-named-A-v2"); err != nil {
		t.Fatal(err)
	}
	mgr.UpdateCatalogAtRevision(config.NewCatalog(loaded.Config.Models), 1)
	if err := mgr.SetModel(ctx, snap.SessionID, "model-a", agent.WithModelProvider("openai")); err != nil {
		t.Fatalf("SetModel model-a: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "4"}); err != nil {
		t.Fatal(err)
	}
	waitAuth(snap.SessionID, 3)

	mu.Lock()
	gotAuth := append([]string(nil), authLog...)
	mu.Unlock()
	if gotAuth[0] != "Bearer sk-named-A" {
		t.Fatalf("turn 1 auth = %q, want Bearer sk-named-A", gotAuth[0])
	}
	if gotAuth[1] != "Bearer sk-named-B" {
		t.Fatalf("turn 2 auth = %q, want Bearer sk-named-B", gotAuth[1])
	}
	if gotAuth[2] != "Bearer sk-named-A-v2" {
		t.Fatalf("turn 4 auth = %q, want rotated Bearer sk-named-A-v2", gotAuth[2])
	}

	// Verify no plaintext secret leaked into SessionSnapshot.
	finalSnap, err := mgr.Snapshot(snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	rawSnap := fmt.Sprintf("%+v", finalSnap)
	for _, secret := range []string{"sk-named-A", "sk-named-B", "sk-named-A-v2"} {
		if strings.Contains(rawSnap, secret) {
			t.Fatalf("plaintext secret %q leaked in SessionSnapshot", secret)
		}
	}
}

func TestSetModelFailedCredentialRebuildNeverSendsOldKeyToNewEndpoint(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")

	type reqRecord struct {
		tag  string
		auth string
	}
	var (
		mu   sync.Mutex
		reqs []reqRecord
	)
	makeServer := func(tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			reqs = append(reqs, reqRecord{tag: tag, auth: r.Header.Get("Authorization")})
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		}))
	}
	srvA := makeServer("A")
	defer srvA.Close()
	srvB := makeServer("B")
	defer srvB.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgTOML := fmt.Sprintf(`
protocol = "openai"
model = "model-a"
provider = "openai"

[[models]]
id = "model-a"
provider = "openai"
base_url = %q
credential = "cred_a"

[[models]]
id = "model-b"
provider = "openai"
base_url = %q
credential = "cred_missing"
`, srvA.URL+"/v1", srvB.URL+"/v1")
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfgStore := config.NewStore(cfgPath)
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("cred_a", "sk-key-A"); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
		Credentials:  creds,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	waitReqs := func(sid string, want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(reqs)
			mu.Unlock()
			snap, err := mgr.Snapshot(sid)
			if err == nil && snap.Status.State == StateIdle && n >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d requests; reqs=%+v", want, reqs)
	}

	ctx := context.Background()
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "model-a", Provider: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "turn A"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(snap.SessionID, 1)

	// Switching to model-b with missing credential must fail cleanly without moving to B.
	if err := mgr.SetModel(ctx, snap.SessionID, "model-b", agent.WithModelProvider("openai")); err == nil {
		t.Fatalf("expected SetModel to model-b with missing credential to fail")
	}

	// Retrying Send must NOT touch srvB (and certainly never send sk-key-A to srvB).
	_ = mgr.Send(ctx, snap.SessionID, SendRequest{Text: "after failed switch"})
	waitReqs(snap.SessionID, 2)
	mu.Lock()
	for _, r := range reqs {
		if r.tag == "B" {
			mu.Unlock()
			t.Fatalf("request leaked to srvB after failed SetModel: %+v", reqs)
		}
	}
	mu.Unlock()

	// Deleting cred_a must NOT trap the user from switching to valid model-b once cred_missing is created.
	if err := creds.Delete("cred_a"); err != nil {
		t.Fatal(err)
	}
	if err := creds.Set("cred_missing", "sk-key-B"); err != nil {
		t.Fatal(err)
	}
	mgr.UpdateCatalogAtRevision(config.NewCatalog(loaded.Config.Models), 1)
	if err := mgr.SetModel(ctx, snap.SessionID, "model-b", agent.WithModelProvider("openai")); err != nil {
		t.Fatalf("SetModel to valid model-b after deleting old cred_a failed: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "turn B"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(snap.SessionID, 3)

	mu.Lock()
	last := reqs[len(reqs)-1]
	mu.Unlock()
	if last.tag != "B" || last.auth != "Bearer sk-key-B" {
		t.Fatalf("expected final request {B Bearer sk-key-B}, got %+v (all=%+v)", last, reqs)
	}
}

func TestSessionManagerModelAliasCredentialRoutingAcrossLifecycle(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")

	type reqRecord struct {
		tag string
		key string
	}
	var (
		mu   sync.Mutex
		reqs []reqRecord
	)
	makeAnthropicServer := func(tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get("X-Api-Key")
			if key == "" {
				key = r.Header.Get("Authorization")
			}
			mu.Lock()
			reqs = append(reqs, reqRecord{tag: tag, key: key})
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-fable-5-2\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
			_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		}))
	}
	srvAlias := makeAnthropicServer("ALIAS")
	defer srvAlias.Close()
	srvCanon := makeAnthropicServer("CANON")
	defer srvCanon.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgTOML := fmt.Sprintf(`
model = "anthropic"

[[models]]
id = "anthropic"
base_url = %q
credential = "key_alias"

[[models]]
id = "claude-fable-5-2"
provider = "anthropic"
base_url = %q
credential = "key_canon"
`, srvAlias.URL, srvCanon.URL)
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfgStore := config.NewStore(cfgPath)
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("key_alias", "sk-alias-111"); err != nil {
		t.Fatal(err)
	}
	if err := creds.Set("key_canon", "sk-canon-222"); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
		Credentials:  creds,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitReqs := func(m *SessionManager, sid string, want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(reqs)
			mu.Unlock()
			snap, err := m.Snapshot(sid)
			if err == nil && snap.Status.State == StateIdle && n >= want {
				if snap.Status.LastError != "" {
					t.Fatalf("unexpected run error: %s", snap.Status.LastError)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d requests; reqs=%+v", want, reqs)
	}

	// 1. Create with bare alias "anthropic" -> ALIAS endpoint with sk-alias-111.
	ctx := context.Background()
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "anthropic"})
	if err != nil {
		t.Fatalf("CreateSession alias: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "alias turn 1"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(mgr, snap.SessionID, 1)

	tr, _ := store.Get(snap.SessionID)
	aliasLeaf := tr.Entries[len(tr.Entries)-1].ID

	// 2. Revision refresh while open -> still ALIAS endpoint with sk-alias-111.
	mgr.UpdateCatalogAtRevision(config.NewCatalog(loaded.Config.Models), 1)
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "alias turn 2 after refresh"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(mgr, snap.SessionID, 2)

	// 3. Switch to canonical "claude-fable-5-2" -> CANON endpoint with sk-canon-222.
	if err := mgr.SetModel(ctx, snap.SessionID, "claude-fable-5-2", agent.WithModelProvider("anthropic")); err != nil {
		t.Fatalf("SetModel canonical: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "canon turn 3"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(mgr, snap.SessionID, 3)

	// 4. SwitchBranch back to aliasLeaf -> ALIAS endpoint with sk-alias-111.
	if _, err := mgr.SwitchBranch(ctx, snap.SessionID, aliasLeaf, false); err != nil {
		t.Fatalf("SwitchBranch back to alias: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "alias turn 4 after switch branch"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(mgr, snap.SessionID, 4)

	// 5. Close & Resume in fresh manager -> still ALIAS endpoint with sk-alias-111.
	if err := mgr.Close(ctx); err != nil {
		t.Fatal(err)
	}
	mgr2, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
		Credentials:  creds,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr2.Close(ctx) }()
	if _, err := mgr2.OpenSession(ctx, snap.SessionID, OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := mgr2.Send(ctx, snap.SessionID, SendRequest{Text: "alias turn 5 after resume"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(mgr2, snap.SessionID, 5)

	mu.Lock()
	got := append([]reqRecord(nil), reqs...)
	mu.Unlock()
	want := []reqRecord{
		{tag: "ALIAS", key: "sk-alias-111"},
		{tag: "ALIAS", key: "sk-alias-111"},
		{tag: "CANON", key: "sk-canon-222"},
		{tag: "ALIAS", key: "sk-alias-111"},
		{tag: "ALIAS", key: "sk-alias-111"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d reqs (%+v), want %d (%+v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("req[%d] = %+v, want %+v (all=%+v)", i, got[i], want[i], got)
		}
	}
}

func TestEditFirstMessageWithNamedCredentialPreservesExplicitEmptyRoot(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")

	type reqRecord struct {
		auth string
		body string
	}
	var (
		mu   sync.Mutex
		reqs []reqRecord
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, reqRecord{auth: r.Header.Get("Authorization"), body: string(bodyBytes)})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"root-m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"root-m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgTOML := fmt.Sprintf(`
protocol = "openai"
model = "root-m"
provider = "openai"

[[models]]
id = "root-m"
provider = "openai"
base_url = %q
credential = "cred_root"
`, srv.URL+"/v1")
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfgStore := config.NewStore(cfgPath)
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("cred_root", "sk-root-999"); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
		Credentials:  creds,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	waitReqs := func(sid string, want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(reqs)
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
		t.Fatalf("timed out waiting for %d requests; reqs=%d", want, len(reqs))
	}

	ctx := context.Background()
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "root-m", Provider: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "UNIQUE_OLD_TURN_MARKER"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(snap.SessionID, 1)

	tr, err := store.Get(snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	var firstUserID string
	for _, e := range tr.Entries {
		if e.Type == session.EntryTypeMessage && e.Message != nil && e.Message.Role == session.RoleUser {
			firstUserID = e.ID
			break
		}
	}
	if firstUserID == "" {
		t.Fatal("missing first user entry")
	}

	if err := mgr.EditFromEntry(ctx, snap.SessionID, firstUserID, SendRequest{Text: "REPLACED_FIRST_TURN"}, false); err != nil {
		t.Fatalf("EditFromEntry first message: %v", err)
	}
	waitReqs(snap.SessionID, 2)

	mu.Lock()
	second := reqs[1]
	mu.Unlock()
	if second.auth != "Bearer sk-root-999" {
		t.Fatalf("edited turn auth = %q, want Bearer sk-root-999", second.auth)
	}
	if strings.Contains(second.body, "UNIQUE_OLD_TURN_MARKER") {
		t.Fatalf("edited first turn leaked old branch history into request body: %s", second.body)
	}

	tr2, err := store.Get(snap.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	foundRootEdit := false
	for _, e := range tr2.Entries {
		if e.ID != firstUserID && e.Type == session.EntryTypeMessage && e.Message != nil && e.Message.Role == session.RoleUser {
			if e.ParentID == "" {
				foundRootEdit = true
			} else {
				t.Fatalf("expected edited first user entry ParentID=\"\", got %q", e.ParentID)
			}
		}
	}
	if !foundRootEdit {
		t.Fatal("did not find new root-level edited user entry")
	}
}

func TestCreateSessionResolvesTargetProviderBeforeCredential(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	type reqRecord struct {
		tag string
		key string
	}
	var (
		mu   sync.Mutex
		reqs []reqRecord
	)
	srvOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, reqRecord{tag: "OPENAI", key: r.Header.Get("Authorization")})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srvOpenAI.Close()

	srvAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Api-Key")
		if key == "" {
			key = r.Header.Get("Authorization")
		}
		mu.Lock()
		reqs = append(reqs, reqRecord{tag: "ANTHROPIC", key: key})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"model-b\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srvAnthropic.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgTOML := fmt.Sprintf(`
provider = "openai"
credential = "key_openai"
model = "model-b"

[[models]]
id = "model-a"
provider = "openai"
base_url = %q

[[models]]
id = "model-b"
provider = "anthropic"
base_url = %q
credential = "key_anthropic"
`, srvOpenAI.URL+"/v1", srvAnthropic.URL)
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfgStore := config.NewStore(cfgPath)
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("key_openai", "sk-openai-AAA"); err != nil {
		t.Fatal(err)
	}
	if err := creds.Set("key_anthropic", "sk-anthropic-BBB"); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
		Credentials:  creds,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	waitReqs := func(sid string, want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(reqs)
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
		t.Fatalf("timed out waiting for %d requests; reqs=%+v", want, reqs)
	}

	ctx := context.Background()
	// Scenario 1: CreateOptions with Model only (Provider empty) where top-level provider differs.
	s1, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "model-b"})
	if err != nil {
		t.Fatalf("CreateSession model-b: %v", err)
	}
	if err := mgr.Send(ctx, s1.SessionID, SendRequest{Text: "scenario 1"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(s1.SessionID, 1)

	// Scenario 2: Default session where top-level model="model-b" (anthropic) differs from top-level provider="openai".
	s2, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateSession default: %v", err)
	}
	if err := mgr.Send(ctx, s2.SessionID, SendRequest{Text: "scenario 2"}); err != nil {
		t.Fatal(err)
	}
	waitReqs(s2.SessionID, 2)

	mu.Lock()
	got := append([]reqRecord(nil), reqs...)
	mu.Unlock()
	for i, r := range got {
		if r.tag != "ANTHROPIC" || r.key != "sk-anthropic-BBB" {
			t.Fatalf("req[%d] = %+v, want {ANTHROPIC sk-anthropic-BBB}", i, r)
		}
	}
}

func TestCreateSessionDefaultDuplicateModelIDRespectsConfigProvider(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	type reqRecord struct {
		tag string
		key string
	}
	var (
		mu   sync.Mutex
		reqs []reqRecord
	)
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, reqRecord{tag: "A", key: r.Header.Get("Authorization")})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"shared-m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"shared-m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Api-Key")
		if key == "" {
			key = r.Header.Get("Authorization")
		}
		mu.Lock()
		reqs = append(reqs, reqRecord{tag: "B", key: key})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"shared-m\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srvB.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	// Entry B has much higher Rank (100 vs 1), but top-level provider="openai" selects Entry A.
	cfgTOML := fmt.Sprintf(`
provider = "openai"
model = "shared-m"

[[models]]
id = "shared-m"
provider = "openai"
base_url = %q
credential = "key_A"
rank = 1

[[models]]
id = "shared-m"
provider = "anthropic"
base_url = %q
credential = "key_B"
rank = 100
`, srvA.URL+"/v1", srvB.URL)
	if err := os.WriteFile(cfgPath, []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := session.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfgStore := config.NewStore(cfgPath)
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("key_A", "sk-A-111"); err != nil {
		t.Fatal(err)
	}
	if err := creds.Set("key_B", "sk-B-222"); err != nil {
		t.Fatal(err)
	}
	loaded, err := cfgStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Options{
		SessionStore: store,
		ConfigStore:  cfgStore,
		Catalog:      config.NewCatalog(loaded.Config.Models),
		Credentials:  creds,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	ctx := context.Background()
	snap, err := mgr.CreateSession(ctx, CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateSession default: %v", err)
	}
	if err := mgr.Send(ctx, snap.SessionID, SendRequest{Text: "hello"}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(reqs)
		mu.Unlock()
		s, err := mgr.Snapshot(snap.SessionID)
		if err == nil && s.Status.State == StateIdle && n >= 1 {
			if s.Status.LastError != "" {
				t.Fatalf("unexpected run error: %s", s.Status.LastError)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	got := append([]reqRecord(nil), reqs...)
	mu.Unlock()
	if len(got) != 1 || got[0].tag != "A" || got[0].key != "Bearer sk-A-111" {
		t.Fatalf("expected [{A Bearer sk-A-111}], got %+v", got)
	}
}
