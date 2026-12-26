package timeline

import (
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/session"
)

func mkMsgEntry(id, parentID string, ts time.Time, role session.Role, text string) session.Entry {
	return session.Entry{
		ID:        id,
		ParentID:  parentID,
		Timestamp: ts,
		Type:      session.EntryTypeMessage,
		Message: &session.Message{
			Role:    role,
			Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: text}},
		},
	}
}

func TestBuildTreeLinearAndBranching(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	tr := &session.Transcript{
		LeafID: "a2-b",
		Entries: []session.Entry{
			mkMsgEntry("u1", "", base, session.RoleUser, "first question"),
			mkMsgEntry("a1", "u1", base.Add(time.Second), session.RoleAssistant, "first answer"),
			// Branch A off a1
			mkMsgEntry("u2-a", "a1", base.Add(2*time.Second), session.RoleUser, "branch A question"),
			mkMsgEntry("a2-a", "u2-a", base.Add(3*time.Second), session.RoleAssistant, "branch A answer"),
			// Branch B off a1 (active)
			mkMsgEntry("u2-b", "a1", base.Add(4*time.Second), session.RoleUser, "branch B question"),
			{
				ID:        "usage-b",
				ParentID:  "u2-b",
				Timestamp: base.Add(4500 * time.Millisecond),
				Type:      session.EntryTypeUsage,
				Usage:     &session.UsageEntryData{InputTokens: 10},
			},
			mkMsgEntry("a2-b", "usage-b", base.Add(5*time.Second), session.RoleAssistant, "branch B answer"),
		},
	}

	tree := BuildTree(tr, "a2-b")
	if tree.CurrentLeafID != "a2-b" {
		t.Fatalf("CurrentLeafID = %q, want a2-b", tree.CurrentLeafID)
	}
	if tree.LeafCount != 2 {
		t.Fatalf("LeafCount = %d, want 2", tree.LeafCount)
	}

	bp, ok := tree.BranchPoints["u2-b"]
	if !ok {
		t.Fatalf("expected BranchPoint on active sibling u2-b, got %+v", tree.BranchPoints)
	}
	if bp.ParentEntryID != "a1" || bp.ActiveIndex != 1 || len(bp.Siblings) != 2 {
		t.Fatalf("unexpected BranchPoint: %+v", bp)
	}
	if bp.Siblings[0].EntryID != "u2-a" || bp.Siblings[0].LeafID != "a2-a" || bp.Siblings[0].Active {
		t.Fatalf("unexpected sibling 0: %+v", bp.Siblings[0])
	}
	if bp.Siblings[1].EntryID != "u2-b" || bp.Siblings[1].LeafID != "a2-b" || !bp.Siblings[1].Active {
		t.Fatalf("unexpected sibling 1: %+v", bp.Siblings[1])
	}

	// Verify usage node is filtered out of Nodes while depth stays compact.
	if len(tree.Nodes) != 6 {
		t.Fatalf("len(Nodes) = %d, want 6: %+v", len(tree.Nodes), tree.Nodes)
	}
	for _, n := range tree.Nodes {
		if n.EntryID == "usage-b" {
			t.Fatal("usage entry must not appear in TreeSnapshot.Nodes")
		}
		if n.EntryID == "a2-b" && (!n.OnActivePath || !n.IsLeaf || n.Depth != 3) {
			t.Fatalf("unexpected node a2-b: %+v", n)
		}
		if n.EntryID == "a2-a" && (n.OnActivePath || !n.IsLeaf || n.Depth != 3) {
			t.Fatalf("unexpected node a2-a: %+v", n)
		}
	}
}

func TestBuildTreeRootDivergenceAndSummaryReplay(t *testing.T) {
	base := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)

	tr := &session.Transcript{
		LeafID: "a1-v2",
		Entries: []session.Entry{
			mkMsgEntry("u1-v1", "", base, session.RoleUser, "old root"),
			mkMsgEntry("a1-v1", "u1-v1", base.Add(time.Second), session.RoleAssistant, "old answer"),
			{
				ID:        "bs-1",
				ParentID:  "",
				Timestamp: base.Add(2 * time.Second),
				Type:      session.EntryTypeBranchSummary,
				BranchSummary: &session.BranchSummaryData{
					FromID:  "a1-v1",
					Summary: "Abandoned root attempt summary",
				},
			},
			mkMsgEntry("u1-v2", "bs-1", base.Add(3*time.Second), session.RoleUser, "new root"),
			mkMsgEntry("a1-v2", "u1-v2", base.Add(4*time.Second), session.RoleAssistant, "new answer"),
		},
	}

	res, err := session.ResolveBranchEntries(tr.Header, tr.Entries, "a1-v2")
	if err != nil {
		t.Fatalf("ResolveBranchEntries: %v", err)
	}
	snap, err := FromTranscript(tr, res)
	if err != nil {
		t.Fatalf("FromTranscript: %v", err)
	}
	if snap.LeafID != "a1-v2" {
		t.Fatalf("snap.LeafID = %q, want a1-v2", snap.LeafID)
	}
	if len(snap.Items) != 3 {
		t.Fatalf("expected 3 items (branch_summary, user, assistant), got %d: %+v", len(snap.Items), snap.Items)
	}
	if snap.Items[0].Kind != ItemNotice || snap.Items[0].Notice == nil || snap.Items[0].Notice.Kind != NoticeBranchSummary {
		t.Fatalf("expected NoticeBranchSummary, got %+v", snap.Items[0])
	}
	if snap.Items[0].Notice.FromEntryID != "a1-v1" || snap.Items[0].Notice.Body != "Abandoned root attempt summary" {
		t.Fatalf("unexpected branch summary payload: %+v", snap.Items[0].Notice)
	}
	if snap.Items[1].EntryID != "u1-v2" || snap.Items[1].ParentEntryID != "bs-1" {
		t.Fatalf("expected EntryID/ParentEntryID populated, got %+v", snap.Items[1])
	}

	// Root divergence branch point should exist for bs-1.
	bp, ok := snap.Tree.BranchPoints["bs-1"]
	if !ok {
		t.Fatalf("expected root BranchPoint for bs-1, got %+v", snap.Tree.BranchPoints)
	}
	if bp.ParentEntryID != "" || len(bp.Siblings) != 2 || bp.ActiveIndex != 1 {
		t.Fatalf("unexpected root BranchPoint: %+v", bp)
	}
	if bp.Siblings[0].EntryID != "u1-v1" || bp.Siblings[0].LeafID != "a1-v1" {
		t.Fatalf("unexpected sibling 0: %+v", bp.Siblings[0])
	}
	if bp.Siblings[1].EntryID != "bs-1" || bp.Siblings[1].LeafID != "a1-v2" {
		t.Fatalf("unexpected sibling 1: %+v", bp.Siblings[1])
	}
}

func TestSyncEntryIDsAlignsLiveItems(t *testing.T) {
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	r := NewReducer(func() time.Time { return base })
	r.AppendUserMessage("hello", nil, "")
	r.AppendNotice(NoticeWarning, NoticeConflict, "conflict", "ignored")
	r.Apply(agent.ToolExecutionStartEvent{ToolCallID: "call-1", ToolName: "bash"})
	r.Apply(agent.MessageEndEvent{TurnID: "t1", MessageID: "m1", Text: "done"})

	replayed := []Item{
		{ID: "user:e-u1", EntryID: "e-u1", ParentEntryID: "", Kind: ItemUser, User: &UserItem{Text: "hello"}},
		{ID: "tool:call-1", EntryID: "e-a1", ParentEntryID: "e-u1", Kind: ItemToolCall, ToolCall: &ToolCallItem{ToolCallID: "call-1"}},
		{ID: "assistant:e-a1:0", EntryID: "e-a1", ParentEntryID: "e-u1", Kind: ItemAssistant, Assistant: &AssistantItem{Text: "done"}},
	}
	tree := TreeSnapshot{CurrentLeafID: "e-a1", LeafCount: 1}
	bindings := r.SyncEntryIDs(replayed, "e-a1", tree)
	if len(bindings) != 3 {
		t.Fatalf("expected 3 bindings, got %d: %+v", len(bindings), bindings)
	}
	snap := r.Snapshot()
	if snap.LeafID != "e-a1" || snap.Tree.CurrentLeafID != "e-a1" {
		t.Fatalf("snapshot leaf/tree not synced: %+v", snap)
	}
	if snap.Items[0].EntryID != "e-u1" || snap.Items[0].ParentEntryID != "" {
		t.Fatalf("user EntryID mismatch: %+v", snap.Items[0])
	}
	if snap.Items[1].EntryID != "" {
		t.Fatalf("transient conflict notice must remain unbound: %+v", snap.Items[1])
	}
	if snap.Items[2].EntryID != "e-a1" || snap.Items[3].EntryID != "e-a1" {
		t.Fatalf("tool/assistant EntryID mismatch: %+v %+v", snap.Items[2], snap.Items[3])
	}
}

func TestBuildTreeNestedAndClone(t *testing.T) {
	base := time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)
	tr := &session.Transcript{
		Entries: []session.Entry{
			mkMsgEntry("u1", "", base, session.RoleUser, "root"),
			mkMsgEntry("u2", "u1", base.Add(time.Second), session.RoleUser, "b1"),
			mkMsgEntry("u3", "u1", base.Add(2*time.Second), session.RoleUser, "b2"),
			mkMsgEntry("u4", "u1", base.Add(3*time.Second), session.RoleUser, "b3"),
			mkMsgEntry("a4-1", "u4", base.Add(4*time.Second), session.RoleAssistant, "nested 1"),
			mkMsgEntry("a4-2", "u4", base.Add(5*time.Second), session.RoleAssistant, "nested 2"),
		},
	}
	tree := BuildTree(tr, "a4-1")
	if tree.LeafCount != 4 {
		t.Fatalf("LeafCount = %d, want 4", tree.LeafCount)
	}
	if bp, ok := tree.BranchPoints["u4"]; !ok || len(bp.Siblings) != 3 || bp.ActiveIndex != 2 {
		t.Fatalf("unexpected outer branch point: %+v", bp)
	}
	if bp, ok := tree.BranchPoints["a4-1"]; !ok || len(bp.Siblings) != 2 || bp.ActiveIndex != 0 {
		t.Fatalf("unexpected nested branch point: %+v", bp)
	}

	cloned := CloneTreeSnapshot(tree)
	cloned.Nodes[0].Preview = "mutated"
	bp := cloned.BranchPoints["u4"]
	bp.Siblings[0].Preview = "mutated"
	cloned.BranchPoints["u4"] = bp

	if tree.Nodes[0].Preview == "mutated" || tree.BranchPoints["u4"].Siblings[0].Preview == "mutated" {
		t.Fatal("CloneTreeSnapshot failed to isolate mutations")
	}
}

func TestBuildTreeAtEmptyRoot(t *testing.T) {
	base := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	tr := &session.Transcript{
		LeafID: "a1",
		Entries: []session.Entry{
			mkMsgEntry("u1", "", base, session.RoleUser, "q1"),
			mkMsgEntry("a1", "u1", base.Add(time.Second), session.RoleAssistant, "a1"),
		},
	}
	snap, err := FromTranscriptAtLeaf(tr, nil, "", true)
	if err != nil {
		t.Fatalf("FromTranscriptAtLeaf: %v", err)
	}
	if snap.LeafID != "" || len(snap.Items) != 0 {
		t.Fatalf("expected empty root replay, got leaf=%q items=%d", snap.LeafID, len(snap.Items))
	}
	if len(snap.Tree.Nodes) != 2 {
		t.Fatalf("expected full tree preserved at empty root, got %d nodes", len(snap.Tree.Nodes))
	}
	for _, n := range snap.Tree.Nodes {
		if n.OnActivePath {
			t.Fatalf("no node should be on active path at empty root: %+v", n)
		}
	}
}

func TestSyncEntryIDsSkipsUnpersistedLeadingMessages(t *testing.T) {
	base := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)

	// Case 1: distinct text [unpersisted "aborted", persisted "ok"] vs replay ["ok"].
	r1 := NewReducer(func() time.Time { return base })
	r1.AppendUserMessage("aborted", nil, "")
	r1.AppendUserMessage("ok", nil, "")
	r1.SyncEntryIDs([]Item{
		{ID: "user:e-ok", EntryID: "e-ok", Kind: ItemUser, User: &UserItem{Text: "ok"}},
	}, "e-ok", TreeSnapshot{CurrentLeafID: "e-ok"})
	snap1 := r1.Snapshot()
	if snap1.Items[0].EntryID != "" {
		t.Fatalf("unpersisted row must remain unbound, got %q", snap1.Items[0].EntryID)
	}
	if snap1.Items[1].EntryID != "e-ok" {
		t.Fatalf("persisted row should bind e-ok, got %q", snap1.Items[1].EntryID)
	}

	// Case 2: duplicate text [unpersisted "hi", persisted "hi"] vs replay ["hi"]
	// is ambiguous and must stay unbound rather than risk misattributing EntryID.
	r2 := NewReducer(func() time.Time { return base })
	r2.AppendUserMessage("hi", nil, "")
	r2.AppendUserMessage("hi", nil, "")
	r2.SyncEntryIDs([]Item{
		{ID: "user:e-hi2", EntryID: "e-hi2", Kind: ItemUser, User: &UserItem{Text: "hi"}},
	}, "e-hi2", TreeSnapshot{CurrentLeafID: "e-hi2"})
	snap2 := r2.Snapshot()
	if snap2.Items[0].EntryID != "" || snap2.Items[1].EntryID != "" {
		t.Fatalf("ambiguous duplicate user messages must stay unbound, got %q and %q", snap2.Items[0].EntryID, snap2.Items[1].EntryID)
	}

	// Case 3: same text & image count, different image bytes (imgA vs imgB).
	r3 := NewReducer(func() time.Time { return base })
	r3.AppendUserMessage("look", []ImageRef{{Data: "QUFB", MIMEType: "image/png"}}, "")
	r3.AppendUserMessage("look", []ImageRef{{Data: "QkJC", MIMEType: "image/png"}}, "")
	r3.SyncEntryIDs([]Item{
		{ID: "user:e-imgA", EntryID: "e-imgA", Kind: ItemUser, User: &UserItem{Text: "look", Images: []ImageRef{{Data: "QUFB", MIMEType: "image/png"}}}},
	}, "e-imgA", TreeSnapshot{CurrentLeafID: "e-imgA"})
	snap3 := r3.Snapshot()
	if snap3.Items[0].EntryID != "e-imgA" || snap3.Items[1].EntryID != "" {
		t.Fatalf("image digest mismatch: got %q and %q (want e-imgA and empty)", snap3.Items[0].EntryID, snap3.Items[1].EntryID)
	}

	// Case 4: already-bound assistant ("ok" -> e-old) + new unpersisted assistant ("ok").
	// Confirmed (EntryID, contentKey) block must be consumed so the new row stays unbound.
	r4 := NewReducer(func() time.Time { return base })
	r4.Reset(Snapshot{
		Items: []Item{
			{ID: "a-old", EntryID: "e-old", Kind: ItemAssistant, Assistant: &AssistantItem{Text: "ok"}},
		},
	})
	r4.Apply(agent.MessageEndEvent{TurnID: "t2", MessageID: "m2", Text: "ok"})
	r4.SyncEntryIDs([]Item{
		{ID: "assistant:e-old:0", EntryID: "e-old", Kind: ItemAssistant, Assistant: &AssistantItem{Text: "ok"}},
	}, "e-old", TreeSnapshot{CurrentLeafID: "e-old"})
	snap4 := r4.Snapshot()
	if snap4.Items[0].EntryID != "e-old" || snap4.Items[1].EntryID != "" {
		t.Fatalf("already-bound assistant block leaked onto unpersisted duplicate: %q, %q", snap4.Items[0].EntryID, snap4.Items[1].EntryID)
	}

	// Case 5: multi-block assistant entry where thinking is already bound, text block is not yet bound.
	r5 := NewReducer(func() time.Time { return base })
	r5.Reset(Snapshot{
		Items: []Item{
			{ID: "th-1", EntryID: "e-multi", Kind: ItemThinking, Thinking: &ThinkingItem{Text: "plan"}},
		},
	})
	r5.Apply(agent.MessageEndEvent{TurnID: "t1", MessageID: "m1", Text: "final answer"})
	r5.SyncEntryIDs([]Item{
		{ID: "thinking:e-multi:0", EntryID: "e-multi", Kind: ItemThinking, Thinking: &ThinkingItem{Text: "plan"}},
		{ID: "assistant:e-multi:1", EntryID: "e-multi", Kind: ItemAssistant, Assistant: &AssistantItem{Text: "final answer"}},
	}, "e-multi", TreeSnapshot{CurrentLeafID: "e-multi"})
	snap5 := r5.Snapshot()
	if snap5.Items[0].EntryID != "e-multi" || snap5.Items[1].EntryID != "e-multi" {
		t.Fatalf("multi-block assistant sibling failed to bind: %q, %q", snap5.Items[0].EntryID, snap5.Items[1].EntryID)
	}
}

func TestBuildTreeMetadataNestedForkDeterministic(t *testing.T) {
	base := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)
	tr := &session.Transcript{
		Entries: []session.Entry{
			{
				ID:        "meta-m",
				ParentID:  "",
				Timestamp: base,
				Type:      session.EntryTypeModelChange,
				ModelChange: &session.ModelChangeData{
					Provider: "openai",
					Model:    "gpt-5",
				},
			},
			mkMsgEntry("u1", "meta-m", base.Add(time.Second), session.RoleUser, "u1"),
			mkMsgEntry("u2", "meta-m", base.Add(2*time.Second), session.RoleUser, "u2"),
			mkMsgEntry("u3", "", base.Add(3*time.Second), session.RoleUser, "u3"),
		},
	}

	for _, active := range []string{"u1", "u2"} {
		for iter := 0; iter < 20; iter++ {
			tree := BuildTreeAtLeaf(tr, active, false)
			all := tree.BranchPointsFor(active)
			if len(all) != 2 {
				t.Fatalf("active=%s iter=%d: expected 2 branch points (outer + inner), got %d: %+v", active, iter, len(all), all)
			}
			// Outer fork at root ("") must come first, inner fork at meta-m second.
			if all[0].ParentEntryID != "" || all[1].ParentEntryID != "meta-m" {
				t.Fatalf("active=%s iter=%d: wrong fork ordering: %+v", active, iter, all)
			}
			// Inner fork must point directly to active sibling.
			if all[1].Siblings[all[1].ActiveIndex].EntryID != active {
				t.Fatalf("active=%s iter=%d: inner fork active mismatch: %+v", active, iter, all[1])
			}
			// Outer fork must anchor directly at active row (u2 when u2 is active).
			if all[0].ActiveEntryID != active {
				t.Fatalf("active=%s iter=%d: outer fork must anchor at %s, got %s", active, iter, active, all[0].ActiveEntryID)
			}
		}
	}
}
