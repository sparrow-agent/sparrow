package runner

import (
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/timeline"
	"testing"
)

func TestReviewFallbackReopen(t *testing.T) {
	a, b, dir := t.TempDir(), t.TempDir(), t.TempDir()
	store, e := session.NewFileStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	h, e := store.Create(session.Header{Cwd: a})
	if e != nil {
		t.Fatal(e)
	}
	entries, e := store.Append(h.ID, session.Entry{Type: session.EntryTypeMessage, Message: &session.Message{Role: session.RoleAssistant, Content: []session.ContentBlock{{Type: session.ContentTypeToolCall, Name: "edit", ID: "c", Arguments: []byte(`{"path":"demo.txt"}`)}}}})
	if e != nil {
		t.Fatal(e)
	}
	results, e := store.Append(h.ID, session.Entry{Type: session.EntryTypeMessage, ParentID: entries[0].ID, Message: &session.Message{Role: session.RoleToolResult, ToolCallID: "c", ToolName: "edit"}})
	if e != nil {
		t.Fatal(e)
	}
	m := &SessionManager{store: store, reviewDir: t.TempDir()}
	ms := &managedSession{mgr: m, id: h.ID, cwd: b}
	tr, e := store.Get(h.ID)
	if e != nil {
		t.Fatal(e)
	}
	snap, e := timeline.FromTranscript(tr, nil)
	if e != nil {
		t.Fatal(e)
	}
	ms.saveProofs(0, map[string]string{"c": digest("edit", "demo.txt")}, snap)
	reopened, e := session.NewFileStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	m.store = reopened
	for _, cwd := range []string{a, b} {
		tr, e := reopened.Get(h.ID)
		if e != nil {
			t.Fatal(e)
		}
		res, e := reopened.ResolveBranch(h.ID, results[0].ID)
		if e != nil {
			t.Fatal(e)
		}
		v, e := timeline.FromTranscriptAtLeaf(tr, res, results[0].ID, false)
		if e != nil {
			t.Fatal(e)
		}
		m.restoreProofs(h.ID, cwd, v)
		p, _ := v.Items[0].ToolCall.ReviewPath(cwd)
		if (p == "demo.txt") != (cwd == b) {
			t.Fatalf("cwd %s got %q", cwd, p)
		}
	}
}
