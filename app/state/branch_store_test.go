package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

func TestChatStateTreeUpdatedBindsEntryIDsWithoutRebuildingRows(t *testing.T) {
	fr := newFakeChatRunner()
	cs := NewChatState(fr, ChatStateOptions{})
	defer cs.Dispose()

	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
	}, 400, 300)

	snap := &runner.SessionSnapshot{
		SessionID: "s-tree",
		Status:    runner.SessionStatus{SessionID: "s-tree", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{ID: "u-live", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "hi"}},
				{ID: "th-live", Kind: timeline.ItemThinking, Thinking: &timeline.ThinkingItem{Text: "plan"}},
				{ID: "a-live", Kind: timeline.ItemAssistant, Assistant: &timeline.AssistantItem{Text: "answer"}},
			},
		},
	}
	bindFake(cs, fr, snap)
	tt.Frame()

	beforeRows := cs.Items.Peek()
	if len(beforeRows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(beforeRows))
	}

	bp := timeline.BranchPoint{
		ParentEntryID: "",
		ActiveEntryID: "e-a1",
		ActiveIndex:   1,
		Siblings: []timeline.BranchSibling{
			{EntryID: "e-a0", LeafID: "e-a0", Preview: "old"},
			{EntryID: "e-a1", LeafID: "e-a1", Preview: "new", Active: true},
		},
	}
	fr.emit("s-tree", runner.SessionEvent{
		SessionID: "s-tree",
		Kind:      runner.SessionEventTreeUpdated,
		Tree: &runner.TreeUpdate{
			LeafID: "e-a1",
			Tree: timeline.TreeSnapshot{
				CurrentLeafID: "e-a1",
				LeafCount:     2,
				BranchPoints:  map[string]timeline.BranchPoint{"e-a1": bp},
			},
			EntryByID: map[string]timeline.EntryBinding{
				"u-live":  {EntryID: "e-u1"},
				"th-live": {EntryID: "e-a1", ParentEntryID: "e-u1"},
				"a-live":  {EntryID: "e-a1", ParentEntryID: "e-u1"},
			},
		},
	})
	tt.Frame()

	afterRows := cs.Items.Peek()
	if len(afterRows) != 3 || afterRows[0] != beforeRows[0] || afterRows[2] != beforeRows[2] {
		t.Fatal("SessionEventTreeUpdated must update rows in place without rebuilding TimelineRow pointers")
	}
	if afterRows[0].EntryID.Peek() != "e-u1" || afterRows[2].EntryID.Peek() != "e-a1" {
		t.Fatalf("EntryIDs not synced: %q, %q", afterRows[0].EntryID.Peek(), afterRows[2].EntryID.Peek())
	}
	// Multi-block assistant turn sharing e-a1 must attach BranchPoint only on ItemAssistant, not ItemThinking.
	if afterRows[1].Branch.Peek() != nil {
		t.Fatal("expected thinking block not to carry duplicate BranchPoint")
	}
	if got := afterRows[2].Branch.Peek(); got == nil || len(got.Siblings) != 2 || got.ActiveIndex != 1 {
		t.Fatalf("expected BranchPoint on assistant row, got %+v", got)
	}
}

func TestAppStoreBranchEditCancelRestoresDraftAndSubmitRoutes(t *testing.T) {
	fr := &stubFullAppRunner{}
	fp := &fakeSidebarProjects{}
	cat := config.NewCatalog([]config.ModelEntry{{ID: "gpt-5", Provider: "openai"}})
	app := NewAppStore(fr, fp, cat)
	defer app.Dispose()

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
	}, 400, 300)

	const part = "\n\n[终端 1 · 终端输出]\n@image:missing"
	app.Chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "s-edit",
		LeafID:    "e-u1",
		Status:    runner.SessionStatus{SessionID: "s-edit", State: runner.StateIdle},
		Tree: timeline.TreeSnapshot{
			CurrentLeafID: "e-u1",
			LeafCount:     1,
			Nodes:         []timeline.TreeNode{{EntryID: "e-u1", ParentID: "", EntryType: "message", Role: "user", Preview: "original"}},
		},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{{ID: "user:e-u1", EntryID: "e-u1", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "original" + part, TerminalParts: []string{part}}}},
		},
	})
	tt.Frame()

	app.Composer.Draft.Set("unsent draft")
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	tt.Frame()
	if app.Chat.EditingBranch.Peek() == nil || app.Composer.Draft.Peek() != "original" {
		t.Fatalf("expected branch edit mode with original text, got edit=%+v draft=%q", app.Chat.EditingBranch.Peek(), app.Composer.Draft.Peek())
	}

	blocks := app.Composer.TerminalBlocks.Peek()
	if len(blocks) != 1 || blocks[0].Text != "@image:missing" {
		t.Fatal(blocks)
	}
	app.Composer.RemoveTerminal(blocks[0])
	if len(app.Composer.TerminalBlocks.Peek()) != 0 || app.Composer.Draft.Peek() != "original" {
		t.Fatal("independent removal")
	}
	app.Chat.CancelEditFrom()
	tt.Frame()
	if app.Chat.EditingBranch.Peek() != nil || app.Composer.Draft.Peek() != "unsent draft" {
		t.Fatalf("cancel must restore previous draft, got edit=%+v draft=%q", app.Chat.EditingBranch.Peek(), app.Composer.Draft.Peek())
	}
}

func TestBranchForkAndExportAndEditFailure(t *testing.T) {
	fr := newFakeChatRunner()
	editErrCh := make(chan error, 1)
	forkCh := make(chan *session.Summary, 1)
	exportCh := make(chan session.ExportOptions, 1)

	fr.editFromFn = func(_ context.Context, _, entryID string, req runner.SendRequest, withSum bool) error {
		if entryID != "e-u1" || req.Text != "revised" || !withSum {
			return errors.New("unexpected edit args")
		}
		return errors.New("boom")
	}
	fr.forkFn = func(_ context.Context, sid, fromID string, opts session.ForkOptions) (*session.Summary, error) {
		return &session.Summary{ID: "fork-99", Cwd: opts.Cwd, Title: opts.Title}, nil
	}
	fr.exportFn = func(_ context.Context, sid, outPath string, opts session.ExportOptions) error {
		exportCh <- opts
		return nil
	}

	cs := NewChatState(fr, ChatStateOptions{
		OnSessionForked: func(s *session.Summary) { forkCh <- s },
	})
	defer cs.Dispose()

	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
	}, 400, 300)

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s-1",
		Cwd:       "/work/app",
		LeafID:    "e-u1",
		Status:    runner.SessionStatus{SessionID: "s-1", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{{ID: "user:e-u1", EntryID: "e-u1", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "v1"}}},
		},
	})
	tt.Frame()

	row := cs.Items.Peek()[0]
	cs.EditWithSummary.Set(true)
	cs.StartEditFrom(row)
	cs.SubmitEditFrom(runner.SendRequest{Text: "revised"}, func(err error) { editErrCh <- err })

	deadline := time.Now().Add(2 * time.Second)
	for {
		tt.Frame()
		select {
		case err := <-editErrCh:
			if err == nil || err.Error() != "boom" {
				t.Fatalf("expected boom error, got %v", err)
			}
			goto checkPreserved
		default:
			if time.Now().After(deadline) {
				t.Fatal("timeout waiting for SubmitEditFrom")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
checkPreserved:
	if cs.EditingBranch.Peek() == nil {
		t.Fatal("failed SubmitEditFrom must keep EditingBranch active so user can retry")
	}

	cs.ForkFrom(row, "My Fork")
	cs.Export("/tmp/out.md", session.ExportOptions{Format: session.FormatMarkdown, Redact: true, LeafID: "e-u1"})
	deadline = time.Now().Add(2 * time.Second)
	var gotFork *session.Summary
	var gotExport *session.ExportOptions
	for gotFork == nil || gotExport == nil {
		tt.Frame()
		select {
		case s := <-forkCh:
			gotFork = s
		case o := <-exportCh:
			cp := o
			gotExport = &cp
		default:
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for fork/export: fork=%v export=%v", gotFork, gotExport)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if gotFork.ID != "fork-99" || gotFork.Cwd != "/work/app" {
		t.Fatalf("unexpected fork summary: %+v", gotFork)
	}
	if !gotExport.Redact || gotExport.LeafID != "e-u1" || gotExport.Format != session.FormatMarkdown {
		t.Fatalf("unexpected export opts: %+v", gotExport)
	}
}

func TestStaleTreeUpdatedClearedByNewerReloaded(t *testing.T) {
	fr := newFakeChatRunner()
	cs := NewChatState(fr, ChatStateOptions{})
	defer cs.Dispose()

	tt := ui.NewTester(func() {
		cs.Bind(ui.Current())
	}, 400, 300)

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s-ord",
		Epoch:     1,
		Seq:       1,
		LeafID:    "leaf-0",
		Status:    runner.SessionStatus{SessionID: "s-ord", State: runner.StateIdle},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{{ID: "u0", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "init"}}},
		},
	})
	tt.Frame()

	// Enqueue stale TreeUpdated followed by newer Reloaded in the same UI flush batch.
	fr.emit("s-ord", runner.SessionEvent{
		SessionID: "s-ord",
		Epoch:     1,
		Seq:       2,
		Kind:      runner.SessionEventTreeUpdated,
		Tree: &runner.TreeUpdate{
			LeafID: "leaf-stale",
			Tree:   timeline.TreeSnapshot{CurrentLeafID: "leaf-stale", LeafCount: 99},
		},
	})
	fr.emit("s-ord", runner.SessionEvent{
		SessionID: "s-ord",
		Epoch:     1,
		Seq:       3,
		Kind:      runner.SessionEventReloaded,
		Snapshot: &runner.SessionSnapshot{
			SessionID: "s-ord",
			Epoch:     1,
			Seq:       3,
			LeafID:    "leaf-new",
			Tree:      timeline.TreeSnapshot{CurrentLeafID: "leaf-new", LeafCount: 2},
			Status:    runner.SessionStatus{SessionID: "s-ord", State: runner.StateIdle},
			Timeline: timeline.Snapshot{
				Items: []timeline.Item{{ID: "u-new", EntryID: "leaf-new", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "new"}}},
			},
		},
	})
	tt.Frame()

	if cs.CurrentLeafID.Peek() != "leaf-new" || cs.Tree.Peek().LeafCount != 2 {
		t.Fatalf("stale TreeUpdated overwrote Reloaded: leaf=%q count=%d", cs.CurrentLeafID.Peek(), cs.Tree.Peek().LeafCount)
	}
}

type blockingEditAppRunner struct {
	stubFullAppRunner
	editStarted chan struct{}
	editRelease chan error
}

func (r *blockingEditAppRunner) EditFromEntry(_ context.Context, _, _ string, _ runner.SendRequest, _ bool) error {
	r.editStarted <- struct{}{}
	return <-r.editRelease
}

func TestBranchEditAtoBtoAClearsSubmittingAndPreservesStash(t *testing.T) {
	fr := &blockingEditAppRunner{
		editStarted: make(chan struct{}, 2),
		editRelease: make(chan error, 2),
	}
	fp := &fakeSidebarProjects{}
	cat := config.NewCatalog([]config.ModelEntry{{ID: "gpt-5", Provider: "openai"}})
	app := NewAppStore(fr, fp, cat)
	defer app.Dispose()

	tt := ui.NewTester(func() {
		app.Bind(ui.Current())
	}, 400, 300)

	snapA := &runner.SessionSnapshot{
		SessionID: "A",
		LeafID:    "a-u1",
		Status:    runner.SessionStatus{SessionID: "A", State: runner.StateIdle},
		Timeline:  timeline.Snapshot{Items: []timeline.Item{{ID: "user:a-u1", EntryID: "a-u1", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "hist A"}}}},
	}
	snapB := &runner.SessionSnapshot{
		SessionID: "B",
		LeafID:    "b-u1",
		Status:    runner.SessionStatus{SessionID: "B", State: runner.StateIdle},
		Timeline:  timeline.Snapshot{Items: []timeline.Item{{ID: "user:b-u1", EntryID: "b-u1", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "hist B"}}}},
	}

	// Verify A draft stash survives A -> B -> A.
	app.Chat.ApplySnapshot(snapA)
	app.Composer.Draft.Set("real unsent draft A")
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	app.Chat.ApplySnapshot(snapB)
	tt.Frame()
	app.Chat.ApplySnapshot(snapA)
	tt.Frame()
	if app.Composer.Draft.Peek() != "real unsent draft A" {
		t.Fatalf("expected original draft A restored after A->B->A, got %q", app.Composer.Draft.Peek())
	}

	// Verify same-session Reloaded during SubmitEditFrom does not clear EditingBranch if Send later fails.
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	app.Composer.Draft.Set("edited A")
	app.Composer.SubmitSend()
	<-fr.editStarted
	app.Chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "A",
		LeafID:    "",
		Status:    runner.SessionStatus{SessionID: "A", State: runner.StateIdle},
	})
	tt.Frame()
	fr.editRelease <- errors.New("send failed after switch")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if !app.Composer.Submitting.Peek() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if app.Chat.EditingBranch.Peek() == nil {
		t.Fatal("same-session Reloaded during EditFromEntry must preserve EditingBranch on failure")
	}
	app.Chat.CancelEditFrom()

	// Verify user-initiated same-session Reload restores original draft stash.
	app.Chat.ApplySnapshot(snapA)
	tt.Frame()
	app.Composer.Draft.Set("real unsent draft A")
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	app.Chat.ApplySnapshot(&runner.SessionSnapshot{
		SessionID: "A",
		LeafID:    "a-u1",
		Status:    runner.SessionStatus{SessionID: "A", State: runner.StateIdle},
		Timeline:  snapA.Timeline,
	})
	tt.Frame()
	if app.Chat.EditingBranch.Peek() != nil || app.Composer.Draft.Peek() != "real unsent draft A" {
		t.Fatalf("user-initiated same-session reload must restore original draft, got edit=%+v draft=%q", app.Chat.EditingBranch.Peek(), app.Composer.Draft.Peek())
	}

	// Verify late SUCCESS after A -> B -> A does NOT wipe restored original draft A.
	app.Chat.ApplySnapshot(snapA)
	tt.Frame()
	app.Composer.Draft.Set("original keep A")
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	app.Composer.Draft.Set("edited A-success")
	app.Composer.SubmitSend()
	<-fr.editStarted
	app.Chat.ApplySnapshot(snapB)
	tt.Frame()
	app.Chat.ApplySnapshot(snapA)
	tt.Frame()
	if app.Composer.Draft.Peek() != "original keep A" {
		t.Fatalf("expected original draft restored on return to A, got %q", app.Composer.Draft.Peek())
	}
	fr.editRelease <- nil
	for i := 0; i < 20; i++ {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if app.Composer.Submitting.Peek() {
		t.Fatal("Submitting stuck true after late success")
	}
	if app.Composer.Draft.Peek() != "original keep A" {
		t.Fatalf("late success wiped restored original draft A, got %q", app.Composer.Draft.Peek())
	}

	// Verify normal in-place success clears only submitted edit text (not newly typed text).
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	app.Composer.Draft.Set("edited A-inplace")
	app.Composer.SubmitSend()
	<-fr.editStarted
	fr.editRelease <- nil
	for i := 0; i < 20; i++ {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if app.Composer.Draft.Peek() != "" || app.Chat.EditingBranch.Peek() != nil {
		t.Fatalf("in-place success should clear submitted text and exit edit mode, got draft=%q edit=%+v", app.Composer.Draft.Peek(), app.Chat.EditingBranch.Peek())
	}

	// Verify submittingBySession["A"] is cleaned up even if completed while viewing B.
	app.Chat.ApplySnapshot(snapA)
	tt.Frame()
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	app.Composer.Draft.Set("edited A2")
	app.Composer.SubmitSend()
	<-fr.editStarted
	app.Chat.ApplySnapshot(snapB)
	tt.Frame()
	fr.editRelease <- errors.New("edit failed")

	// Pump frames while on B so postUIAnySession executes onDone while viewing B.
	for i := 0; i < 20; i++ {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	app.Chat.ApplySnapshot(snapA)
	tt.Frame()
	if app.Composer.Submitting.Peek() {
		t.Fatal("Submitting remained stuck true after cross-session EditFromEntry completion")
	}
}
