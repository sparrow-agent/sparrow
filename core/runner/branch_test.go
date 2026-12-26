package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

func seedBranchingSession(t *testing.T, store session.Store, id, cwd string) {
	t.Helper()
	base := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	if _, err := store.Create(session.Header{
		Version:       session.SchemaVersion,
		ID:            id,
		Title:         "Branching Session",
		Cwd:           cwd,
		Model:         "gpt-5",
		Provider:      "openai",
		ThinkingLevel: "medium",
		CreatedAt:     base,
		UpdatedAt:     base,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(id,
		session.Entry{
			ID:        "u1",
			Timestamp: base,
			Type:      session.EntryTypeMessage,
			Message: &session.Message{
				Role:    session.RoleUser,
				Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "initial prompt"}},
			},
		},
		session.Entry{
			ID:        "a1",
			ParentID:  "u1",
			Timestamp: base.Add(time.Second),
			Type:      session.EntryTypeMessage,
			Message: &session.Message{
				Role:     session.RoleAssistant,
				Model:    "gpt-5",
				Provider: "openai",
				Content:  []session.ContentBlock{{Type: session.ContentTypeText, Text: "initial reply"}},
			},
		},
		session.Entry{
			ID:        "u2-a",
			ParentID:  "a1",
			Timestamp: base.Add(2 * time.Second),
			Type:      session.EntryTypeMessage,
			Message: &session.Message{
				Role:    session.RoleUser,
				Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "branch A"}},
			},
		},
		session.Entry{
			ID:        "a2-a",
			ParentID:  "u2-a",
			Timestamp: base.Add(3 * time.Second),
			Type:      session.EntryTypeMessage,
			Message: &session.Message{
				Role:     session.RoleAssistant,
				Model:    "gpt-5",
				Provider: "openai",
				Content:  []session.ContentBlock{{Type: session.ContentTypeText, Text: "reply A"}},
			},
		},
		session.Entry{
			ID:        "u2-b",
			ParentID:  "a1",
			Timestamp: base.Add(4 * time.Second),
			Type:      session.EntryTypeMessage,
			Message: &session.Message{
				Role:    session.RoleUser,
				Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "branch B"}},
			},
		},
		session.Entry{
			ID:        "mc-b",
			ParentID:  "u2-b",
			Timestamp: base.Add(4500 * time.Millisecond),
			Type:      session.EntryTypeModelChange,
			ModelChange: &session.ModelChangeData{
				Provider: "anthropic",
				Model:    "claude-sonnet",
			},
		},
		session.Entry{
			ID:        "a2-b",
			ParentID:  "mc-b",
			Timestamp: base.Add(5 * time.Second),
			Type:      session.EntryTypeMessage,
			Message: &session.Message{
				Role:     session.RoleAssistant,
				Model:    "claude-sonnet",
				Provider: "anthropic",
				Content:  []session.ContentBlock{{Type: session.ContentTypeText, Text: "reply B"}},
			},
		},
	); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchBranchWithAndWithoutSummary(t *testing.T) {
	store := session.NewMemoryStore()
	cwd := t.TempDir()
	seedBranchingSession(t, store, "s-br", cwd)

	var fs *fakeSession
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(f *fakeSession) {
		fs = f
		fs.leafID = "a2-b"
	})
	m.resumeHandleFunc = func(_ context.Context, s session.Store, id string, _ ...agent.Option) (sessionHandle, error) {
		tr, _ := s.Get(id)
		res, _ := s.ResolveBranch(id, "a2-b")
		fs = newFakeSession(id, tr.Header.Cwd, res.ActiveModel, res.ActiveProvider, res.ActiveThinkingLevel, s, trust.NewMemoryManager(), nil)
		fs.leafID = "a2-b"
		return fs, nil
	}

	var mu sync.Mutex
	var events []SessionEvent
	unsub := m.Subscribe("s-br", func(ev SessionEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	defer unsub()

	snap, err := m.OpenSession(context.Background(), "s-br", OpenOptions{})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if snap.Model != "claude-sonnet" || snap.Provider != "anthropic" {
		t.Fatalf("expected active branch B model claude-sonnet, got %s/%s", snap.Provider, snap.Model)
	}

	// Switch to branch A without summary; model should restore to gpt-5.
	sw, err := m.SwitchBranch(context.Background(), "s-br", "a2-a", false)
	if err != nil {
		t.Fatalf("SwitchBranch(a2-a): %v", err)
	}
	if sw.LeafID != "a2-a" || sw.Model != "gpt-5" || sw.Provider != "openai" {
		t.Fatalf("unexpected snapshot after switch: leaf=%q %s/%s", sw.LeafID, sw.Provider, sw.Model)
	}
	if sw.Status.HasConflict {
		t.Fatal("SwitchBranch must not raise false external conflict")
	}
	if sw.Tree.BranchPoints["u2-a"].ActiveIndex != 0 {
		t.Fatalf("expected BranchPoint on u2-a active index 0, got %+v", sw.Tree.BranchPoints)
	}

	// Switch to non-existent entry fails cleanly without mutating state.
	if _, err := m.SwitchBranch(context.Background(), "s-br", "nope", false); !errors.Is(err, session.ErrEntryNotFound) {
		t.Fatalf("expected ErrEntryNotFound, got %v", err)
	}

	// Switch back to branch B with summary (simulated via switchHook).
	fs.switchHook = func(_ context.Context, f *fakeSession, entryID string, _ ...agent.SwitchLeafOption) error {
		appended, err := f.store.Append(f.id, session.Entry{
			ID:        "bs-1",
			ParentID:  entryID,
			Timestamp: time.Now().UTC(),
			Type:      session.EntryTypeBranchSummary,
			BranchSummary: &session.BranchSummaryData{
				FromID:  f.leafID,
				Summary: "Summary of branch A",
			},
		})
		if err != nil {
			return err
		}
		f.mu.Lock()
		f.leafID = appended[len(appended)-1].ID
		f.mu.Unlock()
		return nil
	}
	swSum, err := m.SwitchBranch(context.Background(), "s-br", "a2-b", true)
	if err != nil {
		t.Fatalf("SwitchBranch with summary: %v", err)
	}
	if swSum.Status.HasConflict {
		t.Fatal("SwitchBranch with summary must not raise false conflict")
	}
	last := swSum.Timeline.Items[len(swSum.Timeline.Items)-1]
	if last.Kind != timeline.ItemNotice || last.Notice == nil || last.Notice.Kind != timeline.NoticeBranchSummary {
		t.Fatalf("expected NoticeBranchSummary item at tail, got %+v", last)
	}

	// Confirm SessionEventReloaded was emitted.
	mu.Lock()
	sawReloaded := false
	for _, ev := range events {
		if ev.Kind == SessionEventReloaded {
			sawReloaded = true
			break
		}
	}
	mu.Unlock()
	if !sawReloaded {
		t.Fatal("expected SessionEventReloaded event")
	}
}

func TestEditFromEntryRootAndConflictAndBusy(t *testing.T) {
	store := session.NewMemoryStore()
	cwd := t.TempDir()
	seedBranchingSession(t, store, "s-edit", cwd)

	var fs *fakeSession
	sentDone := make(chan struct{}, 2)
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)
	m.resumeHandleFunc = func(_ context.Context, s session.Store, id string, _ ...agent.Option) (sessionHandle, error) {
		tr, _ := s.Get(id)
		fs = newFakeSession(id, tr.Header.Cwd, tr.Header.Model, tr.Header.Provider, tr.Header.ThinkingLevel, s, trust.NewMemoryManager(), nil)
		fs.leafID = "a2-b"
		fs.streamHook = func(_ context.Context, f *fakeSession, parts []agent.ContentPart) (string, error) {
			txt := ""
			if len(parts) > 0 {
				txt = parts[0].Text
			}
			_ = f.appendEntry(session.Entry{
				ID:        "u-new-" + txt,
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: txt}}},
			})
			_ = f.appendEntry(session.Entry{
				ID:        "a-new-" + txt,
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleAssistant, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "ok"}}},
			})
			sentDone <- struct{}{}
			return "ok", nil
		}
		return fs, nil
	}

	if _, err := m.OpenSession(context.Background(), "s-edit", OpenOptions{}); err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	// Reject empty payload before touching branch.
	if err := m.EditFromEntry(context.Background(), "s-edit", "u1", SendRequest{}, false); err == nil {
		t.Fatal("expected error for empty EditFromEntry request")
	}
	// Reject non-user entry.
	if err := m.EditFromEntry(context.Background(), "s-edit", "a1", SendRequest{Text: "bad"}, false); err == nil {
		t.Fatal("expected error editing assistant entry")
	}

	// Edit from first user message (root divergence, ParentID == "").
	if err := m.EditFromEntry(context.Background(), "s-edit", "u1", SendRequest{Text: "rootv2"}, false); err != nil {
		t.Fatalf("EditFromEntry(u1): %v", err)
	}
	select {
	case <-sentDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for EditFromEntry run")
	}
	waitIdle(t, m, "s-edit")

	tr, err := store.Get("s-edit")
	if err != nil {
		t.Fatal(err)
	}
	var newUser session.Entry
	for _, e := range tr.Entries {
		if e.ID == "u-new-rootv2" {
			newUser = e
		}
	}
	if newUser.ID == "" || newUser.ParentID != "" {
		t.Fatalf("expected new root branch user entry with empty ParentID, got %+v", newUser)
	}

	// Simulate external modification and ensure SwitchBranch rejects with ErrExternalConflict.
	if _, err := store.Append("s-edit", session.Entry{
		ID:        "ext-cli",
		ParentID:  "a2-a",
		Timestamp: time.Now().UTC(),
		Type:      session.EntryTypeMessage,
		Message:   &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "from cli"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SwitchBranch(context.Background(), "s-edit", "a2-a", false); !errors.Is(err, ErrExternalConflict) {
		t.Fatalf("expected ErrExternalConflict, got %v", err)
	}
}

func TestForkSessionAndExportToFile(t *testing.T) {
	store := session.NewMemoryStore()
	cwd := t.TempDir()
	seedBranchingSession(t, store, "s-fx", cwd)

	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)
	var listDirtyCount int
	var mu sync.Mutex
	unsub := m.SubscribeGlobal(func(ev GlobalEvent) {
		if ev.ListDirty {
			mu.Lock()
			listDirtyCount++
			mu.Unlock()
		}
	})
	defer unsub()

	summary, err := m.ForkSession(context.Background(), "s-fx", "a1", session.ForkOptions{Title: "Forked Title"})
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if summary.Cwd != cwd || summary.Title != "Forked Title" {
		t.Fatalf("unexpected forked summary: %+v", summary)
	}
	mu.Lock()
	ld := listDirtyCount
	mu.Unlock()
	if ld == 0 {
		t.Fatal("expected GlobalEvent{ListDirty: true} after ForkSession")
	}

	// Export Markdown, JSON, and HTML with LeafID scoping.
	outDir := t.TempDir()
	for _, tc := range []struct {
		name   string
		format session.ExportFormat
		expect string
	}{
		{"out.md", session.FormatMarkdown, "initial reply"},
		{"out.json", session.FormatJSON, "initial reply"},
		{"out.html", session.FormatHTML, "initial reply"},
	} {
		outPath := filepath.Join(outDir, tc.name)
		if err := m.ExportSessionToFile(context.Background(), "s-fx", outPath, session.ExportOptions{
			Format: tc.format,
			Redact: true,
			LeafID: "a1",
		}); err != nil {
			t.Fatalf("ExportSessionToFile(%s): %v", tc.name, err)
		}
		data, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", tc.name, err)
		}
		text := string(data)
		if !strings.Contains(text, tc.expect) {
			t.Fatalf("%s missing %q", tc.name, tc.expect)
		}
		if strings.Contains(text, "reply B") {
			t.Fatalf("%s leaked off-branch content", tc.name)
		}
	}
}

func TestFinishRunEmitsTreeUpdatedWithEntryIDs(t *testing.T) {
	store := session.NewMemoryStore()
	cwd := t.TempDir()
	var fs *fakeSession
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(f *fakeSession) {
		fs = f
		fs.streamHook = func(_ context.Context, f *fakeSession, parts []agent.ContentPart) (string, error) {
			_ = f.appendEntry(session.Entry{
				ID:        "entry-u1",
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: parts[0].Text}}},
			})
			f.emit(agent.MessageEndEvent{TurnID: "t1", MessageID: "m1", Text: "hello back"})
			_ = f.appendEntry(session.Entry{
				ID:        "entry-a1",
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleAssistant, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "hello back"}}},
			})
			f.emit(agent.AgentSettledEvent{Reason: "completed"})
			return "hello back", nil
		}
	})

	snap, err := m.CreateSession(context.Background(), CreateOptions{Cwd: cwd, Model: "gpt-5"})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var treeEv *SessionEvent
	unsub := m.Subscribe(snap.SessionID, func(ev SessionEvent) {
		if ev.Kind == SessionEventTreeUpdated {
			cp := ev
			mu.Lock()
			treeEv = &cp
			mu.Unlock()
		}
	})
	defer unsub()

	if err := m.Send(context.Background(), snap.SessionID, SendRequest{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, m, snap.SessionID)

	mu.Lock()
	ev := treeEv
	mu.Unlock()
	if ev == nil || ev.Tree == nil {
		t.Fatal("expected SessionEventTreeUpdated after run settled")
	}
	if ev.Tree.LeafID != "entry-a1" || len(ev.Tree.EntryByID) != 2 {
		t.Fatalf("unexpected tree update: %+v", ev.Tree)
	}
}

func TestSwitchToEmptyRootAndEditFirstMessageNoFalseConflict(t *testing.T) {
	store := session.NewMemoryStore()
	cwd := t.TempDir()
	seedBranchingSession(t, store, "s-root", cwd)

	var fs *fakeSession
	runDone := make(chan struct{}, 4)
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)
	m.resumeHandleFunc = func(_ context.Context, s session.Store, id string, _ ...agent.Option) (sessionHandle, error) {
		tr, _ := s.Get(id)
		fs = newFakeSession(id, tr.Header.Cwd, tr.Header.Model, tr.Header.Provider, tr.Header.ThinkingLevel, s, trust.NewMemoryManager(), nil)
		fs.leafID = "a2-b"
		fs.streamHook = func(_ context.Context, f *fakeSession, parts []agent.ContentPart) (string, error) {
			txt := parts[0].Text
			_ = f.appendEntry(session.Entry{
				ID:        "u-" + txt,
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: txt}}},
			})
			_ = f.appendEntry(session.Entry{
				ID:        "a-" + txt,
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeMessage,
				Message:   &session.Message{Role: session.RoleAssistant, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "ok-" + txt}}},
			})
			runDone <- struct{}{}
			return "ok-" + txt, nil
		}
		return fs, nil
	}

	if _, err := m.OpenSession(context.Background(), "s-root", OpenOptions{}); err != nil {
		t.Fatal(err)
	}

	// Switch to explicit empty root: timeline must be empty (not replaying old branch).
	rootSnap, err := m.SwitchBranch(context.Background(), "s-root", "", false)
	if err != nil {
		t.Fatalf("SwitchBranch empty root: %v", err)
	}
	if rootSnap.LeafID != "" || len(rootSnap.Timeline.Items) != 0 {
		t.Fatalf("expected empty root timeline, got leaf=%q items=%d", rootSnap.LeafID, len(rootSnap.Timeline.Items))
	}
	if rootSnap.Status.HasConflict {
		t.Fatal("empty root switch must not trigger conflict")
	}

	// First message on empty root must NOT trigger false external conflict.
	if err := m.Send(context.Background(), "s-root", SendRequest{Text: "fresh1"}); err != nil {
		t.Fatalf("Send on empty root: %v", err)
	}
	<-runDone
	waitIdle(t, m, "s-root")
	snapAfter, _ := m.Snapshot("s-root")
	if snapAfter.Status.HasConflict {
		t.Fatal("first message on empty root must not trigger false conflict")
	}
	// Follow-up send must succeed.
	if err := m.Send(context.Background(), "s-root", SendRequest{Text: "fresh2"}); err != nil {
		t.Fatalf("second Send after empty root failed: %v", err)
	}
	<-runDone
	waitIdle(t, m, "s-root")
}

func TestEditFromEntryAtomicBlocksConcurrentSwitch(t *testing.T) {
	store := session.NewMemoryStore()
	cwd := t.TempDir()
	seedBranchingSession(t, store, "s-atom", cwd)

	entered := make(chan struct{})
	release := make(chan struct{})
	runDone := make(chan struct{}, 1)
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)
	m.resumeHandleFunc = func(_ context.Context, s session.Store, id string, _ ...agent.Option) (sessionHandle, error) {
		tr, _ := s.Get(id)
		fs := newFakeSession(id, tr.Header.Cwd, tr.Header.Model, tr.Header.Provider, tr.Header.ThinkingLevel, s, trust.NewMemoryManager(), nil)
		fs.leafID = "a2-b"
		fs.streamHook = func(_ context.Context, f *fakeSession, parts []agent.ContentPart) (string, error) {
			close(entered)
			<-release
			runDone <- struct{}{}
			return "ok", nil
		}
		return fs, nil
	}
	if _, err := m.OpenSession(context.Background(), "s-atom", OpenOptions{}); err != nil {
		t.Fatal(err)
	}

	hijackErrCh := make(chan error, 1)
	var once sync.Once
	unsub := m.Subscribe("s-atom", func(ev SessionEvent) {
		if ev.Kind == SessionEventReloaded {
			once.Do(func() {
				<-entered
				_, err := m.SwitchBranch(context.Background(), "s-atom", "a2-a", false)
				hijackErrCh <- err
				close(release)
			})
		}
	})
	defer unsub()

	if err := m.EditFromEntry(context.Background(), "s-atom", "u2-b", SendRequest{Text: "edited"}, false); err != nil {
		t.Fatalf("EditFromEntry: %v", err)
	}
	if err := <-hijackErrCh; !errors.Is(err, agent.ErrSessionBusy) {
		t.Fatalf("expected concurrent SwitchBranch during EditFromEntry Reloaded to fail with ErrSessionBusy, got %v", err)
	}
	<-runDone
	waitIdle(t, m, "s-atom")
}

func TestIdleWriteOpsUpdateTreeAndLeaf(t *testing.T) {
	store := session.NewMemoryStore()
	cwd := t.TempDir()
	seedBranchingSession(t, store, "s-idle", cwd)

	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, nil)
	m.resumeHandleFunc = func(_ context.Context, s session.Store, id string, _ ...agent.Option) (sessionHandle, error) {
		tr, _ := s.Get(id)
		fs := newFakeSession(id, tr.Header.Cwd, tr.Header.Model, tr.Header.Provider, tr.Header.ThinkingLevel, s, trust.NewMemoryManager(), nil)
		fs.leafID = "a2-b"
		fs.compactHook = func(_ context.Context, f *fakeSession) (*agent.CompactionResult, error) {
			_ = f.appendEntry(session.Entry{
				ID:        "cmp-1",
				Timestamp: time.Now().UTC(),
				Type:      session.EntryTypeCompaction,
				Compaction: &session.CompactionData{
					Summary:      "compact summary",
					TokensBefore: 123,
				},
			})
			return &agent.CompactionResult{Summary: "compact summary"}, nil
		}
		return fs, nil
	}
	if _, err := m.OpenSession(context.Background(), "s-idle", OpenOptions{}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var treeEvents []SessionEvent
	unsub := m.Subscribe("s-idle", func(ev SessionEvent) {
		if ev.Kind == SessionEventTreeUpdated {
			mu.Lock()
			treeEvents = append(treeEvents, ev)
			mu.Unlock()
		}
	})
	defer unsub()

	if _, err := m.Compact(context.Background(), "s-idle", ""); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	snap, err := m.Snapshot("s-idle")
	if err != nil {
		t.Fatal(err)
	}
	if snap.LeafID != "cmp-1" || snap.Tree.CurrentLeafID != "cmp-1" {
		t.Fatalf("expected Snapshot.LeafID and Tree.CurrentLeafID updated to cmp-1, got leaf=%q tree=%q", snap.LeafID, snap.Tree.CurrentLeafID)
	}
	mu.Lock()
	count := len(treeEvents)
	mu.Unlock()
	if count == 0 {
		t.Fatal("expected SessionEventTreeUpdated after Compact")
	}
}

func waitIdle(t *testing.T, m *SessionManager, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := m.Snapshot(sessionID)
		if err == nil && snap.Status.State == StateIdle {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s did not return to idle", sessionID)
}
