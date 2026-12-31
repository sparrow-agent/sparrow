package projects

import (
	"context"
	"errors"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/workspace"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/session"
)

func TestRegistryPersistenceAndCorruptedJSON(t *testing.T) {
	tmp := t.TempDir()
	regPath := filepath.Join(tmp, "desktop-projects.json")
	projDir := filepath.Join(tmp, "repo-a")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	store := session.NewMemoryStore()
	svc, err := NewService(store, regPath)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.RegisterProject(projDir); err != nil {
		t.Fatalf("RegisterProject: %v", err)
	}

	// Reload from disk in a fresh Service instance.
	svc2, err := NewService(store, regPath)
	if err != nil {
		t.Fatalf("reload NewService: %v", err)
	}
	groups, err := svc2.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(groups) != 1 || groups[0].Cwd != projDir || !groups[0].Exists || len(groups[0].Sessions) != 0 {
		t.Fatalf("unexpected groups after reload: %+v", groups)
	}

	// Corrupted JSON must fail loudly.
	badPath := filepath.Join(tmp, "bad.json")
	if err := os.WriteFile(badPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewService(store, badPath); err == nil {
		t.Fatal("expected error for corrupted registry JSON")
	}

	// Failed save must not leave the project in memory.
	blockerFile := filepath.Join(tmp, "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	failPath := filepath.Join(blockerFile, "desktop-projects.json")
	svcFail, err := NewService(store, "")
	if err != nil {
		t.Fatalf("NewService failPath: %v", err)
	}
	svcFail.registry.path = failPath
	if err := svcFail.RegisterProject(projDir); err == nil {
		t.Fatal("expected error when registry path parent is a file")
	}
	afterFail, err := svcFail.List(context.Background())
	if err != nil {
		t.Fatalf("List after failed register: %v", err)
	}
	if len(afterFail) != 0 {
		t.Fatalf("failed registration must not appear in List, got %+v", afterFail)
	}
	// Switching to a valid registry path and saving another dir must not persist the failed entry.
	goodPath := filepath.Join(tmp, "good-projects.json")
	otherDir := filepath.Join(tmp, "repo-b")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	svcFail.registry.mu.Lock()
	svcFail.registry.path = goodPath
	svcFail.registry.mu.Unlock()
	if err := svcFail.RegisterProject(otherDir); err != nil {
		t.Fatalf("RegisterProject otherDir: %v", err)
	}
	reloadedGood, err := NewService(store, goodPath)
	if err != nil {
		t.Fatalf("reload goodPath: %v", err)
	}
	goodGroups, err := reloadedGood.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(goodGroups) != 1 || goodGroups[0].Cwd != otherDir {
		t.Fatalf("failed entry leaked into persisted registry: %+v", goodGroups)
	}
}

func TestListGroupingOrderingAndMissingDir(t *testing.T) {
	tmp := t.TempDir()
	dirA := filepath.Join(tmp, "alpha")
	dirB := filepath.Join(tmp, "beta")
	dirMissing := filepath.Join(tmp, "deleted")
	dirEmpty := filepath.Join(tmp, "empty")
	for _, d := range []string{dirA, dirB, dirEmpty} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Symlink pointing to dirA should merge with dirA's group.
	linkA := filepath.Join(tmp, "alpha-link")
	if err := os.Symlink(dirA, linkA); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	store := session.NewMemoryStore()
	mustCreate := func(id, cwd, title string, updated time.Time) {
		t.Helper()
		if _, err := store.Create(session.Header{
			Version:   session.SchemaVersion,
			ID:        id,
			Title:     title,
			Cwd:       cwd,
			Model:     "gpt-5",
			CreatedAt: updated,
			UpdatedAt: updated,
		}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	mustCreate("s-a1", dirA, "older alpha", t0)
	mustCreate("s-a2", linkA, "newer alpha", t0.Add(2*time.Minute))
	mustCreate("s-b1", dirB, "beta work", t0.Add(1*time.Minute))
	mustCreate("s-m1", dirMissing, "gone", t0.Add(-1*time.Minute))
	mustCreate("s-nocwd", "", "floating", t0.Add(10*time.Minute))

	svc, err := NewService(store, "")
	if err != nil {
		t.Fatal(err)
	}
	svc.clock = func() time.Time { return t0.Add(5 * time.Minute) }
	if err := svc.RegisterProject(dirEmpty); err != nil {
		t.Fatal(err)
	}

	groups, err := svc.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(groups) != 5 {
		t.Fatalf("expected 5 groups (symlink merged), got %d: %+v", len(groups), groups)
	}
	if groups[0].Cwd != dirEmpty || len(groups[0].Sessions) != 0 {
		t.Fatalf("expected newly registered empty project first, got %+v", groups[0])
	}
	if len(groups[1].Sessions) != 2 || groups[1].Sessions[0].ID != "s-a2" {
		t.Fatalf("expected merged alpha group second, got %+v", groups[1])
	}
	if groups[2].Cwd != dirB {
		t.Fatalf("expected beta group third, got %+v", groups[2])
	}
	if groups[3].Cwd != dirMissing || groups[3].Exists {
		t.Fatalf("expected missing dir flagged Exists=false, got %+v", groups[3])
	}
	if groups[4].Cwd != "" {
		t.Fatalf("expected empty-cwd group last, got %+v", groups[4])
	}
}

func TestCheckCwdErrors(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.Join(tmp, "file.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		dir  string
	}{
		{"empty", ""},
		{"missing", filepath.Join(tmp, "nope")},
		{"not a dir", filePath},
	} {
		err := CheckCwd("s1", tc.dir)
		var missing *session.MissingCwdError
		if !errors.As(err, &missing) || !errors.Is(err, session.ErrMissingCwd) {
			t.Fatalf("%s: expected MissingCwdError, got %v", tc.name, err)
		}
	}

	if err := CheckCwd("s1", tmp); err != nil {
		t.Fatalf("expected valid dir to pass, got %v", err)
	}
}

func TestSearchCaseInsensitive(t *testing.T) {
	groups := []ProjectView{
		{
			Cwd:  "/work/sparrow",
			Name: "sparrow",
			Sessions: []session.Summary{
				{ID: "1", Title: "Fix Streaming", Model: "claude-opus", Provider: "anthropic"},
				{ID: "2", Title: "Add Tests", Model: "gpt-5", Provider: "openai"},
			},
		},
		{
			Cwd:      "/work/EmptyLab",
			Name:     "EmptyLab",
			Sessions: nil,
		},
	}

	if got := Search(groups, "  "); len(got) != 2 || len(got[0].Sessions) != 2 {
		t.Fatalf("empty query should return all groups: %+v", got)
	}
	if got := Search(groups, "OPUS"); len(got) != 1 || len(got[0].Sessions) != 1 || got[0].Sessions[0].ID != "1" {
		t.Fatalf("model search failed: %+v", got)
	}
	if got := Search(groups, "emptylab"); len(got) != 1 || got[0].Name != "EmptyLab" {
		t.Fatalf("empty project name search failed: %+v", got)
	}
	if got := Search(groups, "sparrow"); len(got) != 1 || len(got[0].Sessions) != 2 {
		t.Fatalf("project match should keep all sessions: %+v", got)
	}
	if got := Search(groups, "nonexistent"); len(got) != 0 {
		t.Fatalf("expected no matches, got %+v", got)
	}
}

func TestForkToNewCwdPreservesHistory(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	dstDir := filepath.Join(tmp, "dst")
	for _, d := range []string{srcDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	store := session.NewMemoryStore()
	hdr, err := store.Create(session.Header{
		Version: session.SchemaVersion,
		ID:      "orig",
		Title:   "Original",
		Cwd:     srcDir,
		Model:   "gpt-5",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(hdr.ID,
		session.Entry{
			ID:        "e1",
			Type:      session.EntryTypeMessage,
			Timestamp: time.Now().UTC(),
			Message: &session.Message{
				Role:    session.RoleUser,
				Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "hello"}},
			},
		},
		session.Entry{
			ID:        "e2",
			ParentID:  "e1",
			Type:      session.EntryTypeMessage,
			Timestamp: time.Now().UTC(),
			Message: &session.Message{
				Role:    session.RoleAssistant,
				Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "hi there"}},
			},
		},
	); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(store, filepath.Join(tmp, "desktop-projects.json"))
	if err != nil {
		t.Fatal(err)
	}
	forked, err := svc.ForkToNewCwd(hdr.ID, dstDir, "Forked")
	if err != nil {
		t.Fatalf("ForkToNewCwd: %v", err)
	}
	if forked.Cwd != dstDir || forked.Title != "Forked" {
		t.Fatalf("unexpected forked summary: %+v", forked)
	}
	tr, err := store.Get(forked.ID)
	if err != nil {
		t.Fatalf("store.Get forked: %v", err)
	}
	if len(tr.Entries) != 2 {
		t.Fatalf("expected all 2 history entries copied to fork, got %d", len(tr.Entries))
	}

	forkedFromFirst, err := svc.ForkFromEntry(hdr.ID, "e1", dstDir, "ForkedFromE1")
	if err != nil {
		t.Fatalf("ForkFromEntry: %v", err)
	}
	tr1, err := store.Get(forkedFromFirst.ID)
	if err != nil {
		t.Fatalf("store.Get forkedFromFirst: %v", err)
	}
	if len(tr1.Entries) != 1 || tr1.Entries[0].ID != "e1" {
		t.Fatalf("expected only entry e1 copied, got %+v", tr1.Entries)
	}
	if _, err := svc.ForkFromEntry(hdr.ID, "", dstDir, "Bad"); err == nil {
		t.Fatal("expected error for empty fromEntryID")
	}

	// Empty session (header only, zero entries) must still fork cleanly via ForkToNewCwd.
	emptyHdr, err := store.Create(session.Header{
		Version: session.SchemaVersion,
		ID:      "empty-orig",
		Title:   "Empty",
		Cwd:     srcDir,
		Model:   "gpt-5",
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyFork, err := svc.ForkToNewCwd(emptyHdr.ID, dstDir, "Empty Fork")
	if err != nil {
		t.Fatalf("ForkToNewCwd on empty session failed: %v", err)
	}
	emptyTr, err := store.Get(emptyFork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyTr.Entries) != 0 || emptyFork.Cwd != dstDir {
		t.Fatalf("unexpected empty fork: %+v entries=%d", emptyFork, len(emptyTr.Entries))
	}
}

func TestRegisterBroadcastAfterCommit(t *testing.T) {
	svc, err := NewService(session.NewMemoryStore(), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls := 0
	var off func()
	off = svc.Subscribe(func() {
		calls++
		off()
		groups, err := svc.List(context.Background())
		if err != nil || len(groups) != 1 || groups[0].Cwd != dir {
			t.Fatalf("post-commit list %v, %v", groups, err)
		}
	})
	if svc.RegisterProject("") == nil || calls != 0 {
		t.Fatal("invalid registration broadcast")
	}
	for range 2 {
		if err := svc.RegisterProject(dir); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("got %d broadcasts", calls)
	}
}

func TestManagedOriginAfterRestart(t *testing.T) {
	ctx := t.Context()
	d := t.TempDir()
	parent, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "base"}} {
		if out, e := exec.Command("git", append([]string{"-C", d}, args...)...).CombinedOutput(); e != nil {
			t.Fatal(string(out), e)
		}
	}
	root, e := workspace.Open(d)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	list, e := gitx.Worktrees(ctx, root)
	if e != nil {
		t.Fatal(e)
	}
	plan, e := list.Plan(ctx, parent, "linked", "topic")
	if e != nil {
		t.Fatal(e)
	}
	target, origin, e := plan.Create(ctx)
	if e != nil {
		t.Fatal(e)
	}
	registry := filepath.Join(t.TempDir(), "projects.json")
	load := func() *Service {
		svc, e := NewService(session.NewMemoryStore(), registry)
		if e != nil {
			t.Fatal(e)
		}
		return svc
	}
	svc := load()
	if e = svc.RegisterCreated(origin, func() error { return target.Check(ctx, origin.Path) }); e != nil {
		t.Fatal(e)
	}
	svc = load()
	if e = svc.RegisterProject(origin.Path); e != nil {
		t.Fatal(e)
	}
	if got, ok := svc.ManagedOrigin(ctx, origin.Path); !ok || got != origin {
		t.Fatal(got)
	}
	moved := origin.Path + "-old"
	if e = os.Rename(origin.Path, moved); e != nil {
		t.Fatal(e)
	}
	if e = os.Mkdir(origin.Path, 0700); e != nil {
		t.Fatal(e)
	}
	if _, ok := load().ManagedOrigin(ctx, origin.Path); ok {
		t.Fatal("replaced directory claimed")
	}
	if e = svc.RegisterProject(origin.Path); e != nil {
		t.Fatal(e)
	}
	if got := load().registry.snapshot(); len(got) != 1 || got[0].Origin != nil {
		t.Fatal(got)
	}
}
