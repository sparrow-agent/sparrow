package timeline

import (
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/session"
	"testing"
	"time"
)

func TestReviewEligibility(t *testing.T) {
	args := []byte(`{"path":"dir/中文 a"}`)
	r := NewReducer(time.Now)
	r.Apply(agent.ToolExecutionStartEvent{ToolCallID: "c", ToolName: "edit", Arguments: args})
	tc := r.Apply(agent.ToolExecutionEndEvent{ToolCallID: "c", ToolName: "edit"})[0].Item.ToolCall
	if p, _ := tc.ReviewPath("/work"); p != "dir/中文 a" {
		t.Fatal(p)
	}
	tr := &session.Transcript{Header: session.Header{Cwd: "/work"}, Entries: []session.Entry{
		{ID: "a", Type: session.EntryTypeMessage, Message: &session.Message{Role: session.RoleAssistant, Content: []session.ContentBlock{{Type: session.ContentTypeToolCall, Name: "write", ID: "c", Arguments: args}}}},
		{ID: "b", ParentID: "a", Type: session.EntryTypeMessage, Message: &session.Message{Role: session.RoleToolResult, ToolCallID: "c", ToolName: "write"}},
	}}
	check := func(cwd, want string) {
		t.Helper()
		snap, e := FromTranscript(tr, nil)
		if e != nil {
			t.Fatal(e)
		}
		if p, _ := snap.Items[0].ToolCall.ReviewPath(cwd); p != want {
			t.Fatal(p, want)
		}
	}
	check("/work", "dir/中文 a")
	check("/other", "")
	tr.Header.ParentSession = "old"
	check("/work", "")
	tr.Header.ParentSession = ""
	tr.Entries[1].Message.IsError = true
	check("/work", "")
	tr.Entries = tr.Entries[:1]
	check("/work", "")
	for _, bad := range []string{`{}`, `{"path":"../escape"}`, `{"path":"/work2/a"}`, `{"path":".git/config"}`} {
		tc.Arguments = []byte(bad)
		if p, _ := tc.ReviewPath("/work"); p != "" {
			t.Fatal(p)
		}
	}
}
