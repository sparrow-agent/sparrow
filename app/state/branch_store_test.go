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
			Items: []timeline.Item{{ID: "user:e-u1", EntryID: "e-u1", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "original"}}},
		},
	})
	tt.Frame()

	app.Composer.Draft.Set("unsent draft")
	app.Chat.StartEditFrom(app.Chat.Items.Peek()[0])
	tt.Frame()
	if app.Chat.EditingBranch.Peek() == nil || app.Composer.Draft.Peek() != "original" {
		t.Fatalf("expected branch edit mode with original text, got edit=%+v draft=%q", app.Chat.EditingBranch.Peek(), app.Composer.Draft.Peek())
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
