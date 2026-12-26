package chat

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

func TestBranchSwitcherSummaryAndExportDialog(t *testing.T) {
	fr := newFakeRunner()
	fr.snaps = make(map[string]*runner.SessionSnapshot)
	cs := state.NewChatState(fr, state.ChatStateOptions{})
	defer cs.Dispose()

	saveCalled := make(chan mygo.SaveDialogOptions, 1)
	saveFn := func(opts mygo.SaveDialogOptions) (string, error) {
		saveCalled <- opts
		return "", nil
	}

	tt := ui.NewTester(func() {
		ViewWithOptions(cs, nil, Options{SaveFile: saveFn})
	}, 960, 720)

	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "s-br-ui",
		Title:     "Demo Branch",
		LeafID:    "e-u2",
		Status:    runner.SessionStatus{SessionID: "s-br-ui", State: runner.StateIdle},
		Tree: timeline.TreeSnapshot{
			CurrentLeafID: "e-u2",
			LeafCount:     2,
			BranchPoints: map[string]timeline.BranchPoint{
				"e-u2": {
					ParentEntryID: "",
					ActiveEntryID: "e-u2",
					ActiveIndex:   1,
					Siblings: []timeline.BranchSibling{
						{EntryID: "e-u1", LeafID: "e-u1", Preview: "old"},
						{EntryID: "e-u2", LeafID: "e-u2", Preview: "new", Active: true},
					},
				},
			},
			Nodes: []timeline.TreeNode{
				{EntryID: "e-u1", EntryType: "message", Role: "user", Preview: "old", IsLeaf: true},
				{EntryID: "e-u2", EntryType: "message", Role: "user", Preview: "new", IsLeaf: true, OnActivePath: true},
			},
		},
		Timeline: timeline.Snapshot{
			Items: []timeline.Item{
				{
					ID:        "notice:bs-1",
					EntryID:   "bs-1",
					Kind:      timeline.ItemNotice,
					Timestamp: time.Now(),
					Notice: &timeline.NoticeItem{
						Level: timeline.NoticeInfo,
						Kind:  timeline.NoticeBranchSummary,
						Title: "分支切换摘要",
						Body:  "summary details body",
					},
				},
				{
					ID:      "user:e-u2",
					EntryID: "e-u2",
					Kind:    timeline.ItemUser,
					User:    &timeline.UserItem{Text: "new question"},
				},
			},
		},
	})
	tt.Frame()

	// Branch switcher displays 2 / 2 and HeaderBar displays branch count.
	if !tt.HasText("2 / 2") {
		t.Fatal("expected inline branch switcher text '2 / 2'")
	}
	if !tt.HasText("分支树 (2)") {
		t.Fatal("expected header button '分支树 (2)'")
	}

	// Branch summary starts collapsed and expands on click.
	if tt.HasText("summary details body") {
		t.Fatal("expected branch summary collapsed initially")
	}
	tt.Click("展开")
	tt.Frame()
	if !tt.HasText("summary details body") {
		t.Fatal("expected branch summary body visible after clicking expand")
	}

	// Export dialog opens and invokes saveFile callback.
	tt.Click("导出")
	tt.Frame()
	tt.Click("选择路径并导出")
	select {
	case opts := <-saveCalled:
		if opts.DefaultPath != "Demo Branch.md" {
			t.Fatalf("unexpected default export path: %q", opts.DefaultPath)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for saveFile callback")
	}
}

func TestExportDialogCapturesSessionBeforeAsyncSave(t *testing.T) {
	fr := newFakeRunner()
	fr.snaps = make(map[string]*runner.SessionSnapshot)
	cs := state.NewChatState(fr, state.ChatStateOptions{})
	defer cs.Dispose()

	saveStarted := make(chan struct{}, 1)
	saveRelease := make(chan string, 1)
	saveFn := func(opts mygo.SaveDialogOptions) (string, error) {
		saveStarted <- struct{}{}
		return <-saveRelease, nil
	}

	// Track exported session ID safely across goroutines.
	type exportCall struct {
		sid  string
		opts session.ExportOptions
	}
	exportedCh := make(chan exportCall, 1)
	fr.exportFn = func(_ context.Context, sid, _ string, opts session.ExportOptions) error {
		exportedCh <- exportCall{sid: sid, opts: opts}
		return nil
	}

	tt := ui.NewTester(func() {
		ViewWithOptions(cs, nil, Options{SaveFile: saveFn})
	}, 960, 720)

	snapA := &runner.SessionSnapshot{
		SessionID: "sess-A",
		Title:     "Secret A",
		LeafID:    "leaf-A",
		Status:    runner.SessionStatus{SessionID: "sess-A", State: runner.StateIdle},
		Timeline:  timeline.Snapshot{Items: []timeline.Item{{ID: "u-a", EntryID: "leaf-A", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "A"}}}},
	}
	snapB := &runner.SessionSnapshot{
		SessionID: "sess-B",
		Title:     "Secret B",
		LeafID:    "leaf-B",
		Status:    runner.SessionStatus{SessionID: "sess-B", State: runner.StateIdle},
		Timeline:  timeline.Snapshot{Items: []timeline.Item{{ID: "u-b", EntryID: "leaf-B", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "B"}}}},
	}

	bindFake(cs, fr, snapA)
	tt.Frame()
	tt.Click("导出")
	tt.Frame()
	tt.Click("选择路径并导出")
	<-saveStarted

	// Switch to session B while Save dialog is still open.
	bindFake(cs, fr, snapB)
	tt.Frame()
	saveRelease <- "/tmp/secret-a.md"

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		select {
		case got := <-exportedCh:
			if got.sid != "sess-A" || got.opts.LeafID != "leaf-A" {
				t.Fatalf("expected export bound to sess-A/leaf-A, got %s/%s", got.sid, got.opts.LeafID)
			}
			return
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	t.Fatal("timeout waiting for captured export")
}

func TestExportDialogBlocksEmptyRootCurrentBranchExport(t *testing.T) {
	fr := newFakeRunner()
	fr.snaps = make(map[string]*runner.SessionSnapshot)
	cs := state.NewChatState(fr, state.ChatStateOptions{})
	defer cs.Dispose()

	called := false
	saveFn := func(opts mygo.SaveDialogOptions) (string, error) {
		called = true
		return "/tmp/should-not-happen.md", nil
	}

	tt := ui.NewTester(func() {
		ViewWithOptions(cs, nil, Options{SaveFile: saveFn})
	}, 960, 720)

	// Session positioned at empty root (LeafID == "") with an optimistic user item.
	bindFake(cs, fr, &runner.SessionSnapshot{
		SessionID: "sess-empty-root",
		Title:     "Root Edit",
		LeafID:    "",
		Status:    runner.SessionStatus{SessionID: "sess-empty-root", State: runner.StateRunning},
		Timeline:  timeline.Snapshot{Items: []timeline.Item{{ID: "u-opt", Kind: timeline.ItemUser, User: &timeline.UserItem{Text: "optimistic"}}}},
	})
	tt.Frame()
	tt.Click("导出")
	tt.Frame()
	tt.Click("选择路径并导出")
	tt.Frame()
	if called {
		t.Fatal("current-branch-only export must NOT widen to all branches when LeafID is empty")
	}
}
