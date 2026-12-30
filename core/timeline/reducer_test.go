package timeline

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/session"
)

func fixedClock(start time.Time) func() time.Time {
	cur := start
	return func() time.Time {
		t := cur
		cur = cur.Add(time.Second)
		return t
	}
}

func TestReducerAll17EventsAndMultiTurn(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	r := NewReducer(fixedClock(t0))

	// User prompt
	pUser := r.AppendUserMessage("Fix bug", []ImageRef{{Data: "abc", MIMEType: "image/png"}}, "")
	if pUser.Op != OpAppend || pUser.Item == nil || pUser.Item.Kind != ItemUser {
		t.Fatalf("unexpected user patch: %+v", pUser)
	}

	// 1. AgentStartEvent
	r.Apply(agent.AgentStartEvent{SessionID: "s1"})

	// 2. ThinkingDeltaEvent
	p1 := r.Apply(agent.ThinkingDeltaEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "Checking "})
	if len(p1) != 1 || p1[0].Op != OpAppend || p1[0].Item.ID != "thinking:run-1:turn-1:msg-1" || !p1[0].Item.Thinking.Streaming {
		t.Fatalf("unexpected thinking append: %+v", p1)
	}
	p2 := r.Apply(agent.ThinkingDeltaEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "files"})
	if len(p2) != 1 || p2[0].Op != OpUpdate || p2[0].Item.Thinking.Text != "Checking files" {
		t.Fatalf("unexpected thinking update: %+v", p2)
	}

	// 3. MessageDeltaEvent closes thinking and streams assistant
	p3 := r.Apply(agent.MessageDeltaEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "partial dup "})
	if len(p3) != 2 {
		t.Fatalf("expected thinking close + assistant append, got %d patches", len(p3))
	}
	if p3[0].Op != OpUpdate || p3[0].Item.Kind != ItemThinking || p3[0].Item.Thinking.Streaming {
		t.Fatalf("expected thinking closed: %+v", p3[0])
	}
	if p3[1].Op != OpAppend || p3[1].Item.ID != "assistant:run-1:turn-1:msg-1" || !p3[1].Item.Assistant.Streaming {
		t.Fatalf("expected assistant append: %+v", p3[1])
	}
	r.Apply(agent.MessageDeltaEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "partial dup again"})

	// 4. MessageEndEvent overwrites repeated deltas with authoritative text
	p4 := r.Apply(agent.MessageEndEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "Authoritative text"})
	if len(p4) != 1 || p4[0].Op != OpUpdate || p4[0].Item.Assistant.Text != "Authoritative text" || p4[0].Item.Assistant.Streaming {
		t.Fatalf("expected authoritative overwrite: %+v", p4)
	}

	// 5. UsageEvent backfills provider/model on assistant item
	p5 := r.Apply(agent.UsageEvent{
		TurnID:    "turn-1",
		MessageID: "msg-1",
		Provider:  "anthropic",
		Model:     "claude-opus",
		Usage: agent.Usage{
			InputTokens:         100,
			OutputTokens:        50,
			CacheReadTokens:     300,
			CacheWriteTokens:    100,
			EstimatedCostUSD:    0.12,
			ContextUsedTokens:   550,
			ContextWindowTokens: 1000,
		},
	})
	if len(p5) != 1 || p5[0].Item == nil || p5[0].Item.Assistant.Provider != "anthropic" || p5[0].Item.Assistant.Model != "claude-opus" {
		t.Fatalf("expected provider/model backfill: %+v", p5)
	}
	if !p5[0].Usage.HasCacheActivity || math.Abs(p5[0].Usage.CacheHitRatio-0.6) > 1e-9 {
		t.Fatalf("expected anthropic cache hit ratio 0.6, got %+v", p5[0].Usage)
	}
	if math.Abs(p5[0].Usage.ContextUsageRatio-0.55) > 1e-9 {
		t.Fatalf("expected context usage ratio 0.55, got %+v", p5[0].Usage)
	}

	// 6. ToolExecutionStartEvent
	args := json.RawMessage(`{"command":"ls -la"}`)
	p6 := r.Apply(agent.ToolExecutionStartEvent{
		TurnID:     "turn-1",
		MessageID:  "msg-1",
		ToolCallID: "tc-1",
		ToolName:   "bash",
		Arguments:  args,
	})
	if len(p6) != 1 || p6[0].Op != OpAppend || p6[0].Item.ID != "tool:tc-1" || p6[0].Item.ToolCall.Status != ToolRunning {
		t.Fatalf("unexpected tool start: %+v", p6)
	}
	// Mutating original args slice must not affect reducer state.
	args[0] = 'X'

	// 7. ApprovalRequiredEvent
	p7 := r.Apply(agent.ApprovalRequiredEvent{
		ApprovalID: "apr-1",
		TurnID:     "turn-1",
		ToolCallID: "tc-1",
		ToolName:   "bash",
		Summary:    "ls -la",
		Arguments:  json.RawMessage(`{"command":"ls -la"}`),
		WorkingDir: "/repo",
	})
	if len(p7) != 2 || p7[0].Item.ToolCall.Status != ToolAwaitingApproval || p7[1].Item.Approval.Status != ApprovalPending {
		t.Fatalf("unexpected approval required: %+v", p7)
	}

	// 8. ApprovalResolvedEvent (allowed)
	p8 := r.Apply(agent.ApprovalResolvedEvent{
		ApprovalID: "apr-1",
		TurnID:     "turn-1",
		ToolCallID: "tc-1",
		ToolName:   "bash",
		Allowed:    true,
		Scope:      agent.ApprovalScopeSession,
	})
	if len(p8) != 2 || p8[0].Item.Approval.Status != ApprovalAllowed || p8[1].Item.ToolCall.Status != ToolRunning {
		t.Fatalf("unexpected approval resolved: %+v", p8)
	}

	// 9. ToolExecutionUpdateEvent (text + image placeholder)
	p9 := r.Apply(agent.ToolExecutionUpdateEvent{
		ToolCallID: "tc-1",
		ToolName:   "bash",
		Result: agent.ToolResult{
			Content: []agent.ToolResultContent{
				{Type: agent.ToolResultContentText, Text: "line1"},
				{Type: agent.ToolResultContentImage, MIMEType: "image/png"},
			},
		},
	})
	if len(p9) != 1 || p9[0].Item.ToolCall.PartialOutput != "line1\n[image: image/png]" {
		t.Fatalf("unexpected tool update: %+v", p9)
	}

	// 10. SubagentUpdateEvent on new tool call creates running card
	p10 := r.Apply(agent.SubagentUpdateEvent{
		TurnID:      "turn-1",
		ToolCallID:  "tc-sub",
		Description: "task",
		Activity:    "scanning",
		Tokens:      1200,
	})
	if len(p10) != 1 || p10[0].Op != OpAppend || p10[0].Item.ToolCall.SubagentActivity != "scanning" || p10[0].Item.ToolCall.SubagentTokens != 1200 {
		t.Fatalf("unexpected subagent update: %+v", p10)
	}

	// 11. ToolExecutionEndEvent
	p11 := r.Apply(agent.ToolExecutionEndEvent{
		ToolCallID: "tc-1",
		ToolName:   "bash",
		Result: agent.ToolResult{
			Content: []agent.ToolResultContent{{Type: agent.ToolResultContentText, Text: "done"}},
		},
		IsError: false,
	})
	if len(p11) != 1 || p11[0].Item.ToolCall.Status != ToolCompleted || p11[0].Item.ToolCall.FinalOutput != "done" {
		t.Fatalf("unexpected tool end: %+v", p11)
	}

	// 12. QueueUpdateEvent
	p12 := r.Apply(agent.QueueUpdateEvent{Kind: "steer", Action: "enqueued", SteerCount: 1, FollowUpCount: 2})
	if len(p12) != 1 || p12[0].Item != nil || p12[0].Queue.SteerCount != 1 || p12[0].Queue.FollowUpCount != 2 {
		t.Fatalf("unexpected queue update: %+v", p12)
	}

	// 13. CompactionStartEvent & 14. CompactionEndEvent update in place
	p13 := r.Apply(agent.CompactionStartEvent{Reason: "threshold", TokensBefore: 50000})
	if len(p13) != 1 || p13[0].Op != OpAppend || p13[0].Item.Notice.Kind != NoticeCompaction {
		t.Fatalf("unexpected compaction start: %+v", p13)
	}
	p14 := r.Apply(agent.CompactionEndEvent{
		Reason:          "threshold",
		TokensBefore:    50000,
		TokensAfter:     12000,
		SummarizedCount: 10,
		KeptCount:       4,
	})
	if len(p14) != 1 || p14[0].Op != OpUpdate || p14[0].Item.ID != p13[0].Item.ID || !strings.Contains(p14[0].Item.Notice.Body, "50000 → 12000") {
		t.Fatalf("unexpected compaction end: %+v", p14)
	}

	// 15. ErrorEvent (recoverable warning)
	p15 := r.Apply(agent.ErrorEvent{Code: "rate_limit", Message: "retrying", Recoverable: true})
	if len(p15) != 1 || p15[0].Item.Notice.Level != NoticeWarning || !strings.Contains(p15[0].Item.Notice.Title, "rate_limit") {
		t.Fatalf("unexpected error patch: %+v", p15)
	}

	// Pending approval + streaming item before AgentEnd/AgentSettled
	r.Apply(agent.ApprovalRequiredEvent{ApprovalID: "apr-2", ToolCallID: "tc-sub", ToolName: "bash", Summary: "rm"})
	r.Apply(agent.MessageDeltaEvent{TurnID: "turn-2", MessageID: "msg-2", Text: "trailing"})

	// 16. AgentEndEvent closes streaming
	p16 := r.Apply(agent.AgentEndEvent{TurnCount: 2, Reason: "aborted"})
	if len(p16) != 1 || p16[0].Item.Assistant.Streaming {
		t.Fatalf("expected agent end to stop streaming: %+v", p16)
	}

	// 17. AgentSettledEvent aborts pending approvals, zeroes queue, appends abort notice
	p17 := r.Apply(agent.AgentSettledEvent{
		TurnCount: 2,
		Reason:    "aborted",
		Usage:     agent.Usage{ContextUsedTokens: 800, ContextWindowTokens: 1000},
	})
	var sawApprovalAborted, sawToolErr, sawAbortNotice bool
	for _, p := range p17 {
		if p.Queue.SteerCount != 0 || p.Queue.FollowUpCount != 0 {
			t.Fatalf("expected queue zeroed on settle: %+v", p)
		}
		if p.Item == nil {
			continue
		}
		if p.Item.Kind == ItemApproval && p.Item.Approval.Status == ApprovalAborted {
			sawApprovalAborted = true
		}
		if p.Item.Kind == ItemToolCall && p.Item.ToolCall.ToolCallID == "tc-sub" && p.Item.ToolCall.Status == ToolError {
			sawToolErr = true
		}
		if p.Item.Kind == ItemNotice && p.Item.Notice.Kind == NoticeAbort {
			sawAbortNotice = true
		}
	}
	if !sawApprovalAborted || !sawToolErr || !sawAbortNotice {
		t.Fatalf("expected aborted approval, tool error, and notice, patches=%+v", p17)
	}

	snap := r.Snapshot()
	if snap.Usage.ContextUsedTokens != 800 || math.Abs(snap.Usage.ContextUsageRatio-0.8) > 1e-9 {
		t.Fatalf("unexpected final usage: %+v", snap.Usage)
	}
	for _, item := range snap.Items {
		if item.ID == "tool:tc-1" && string(item.ToolCall.Arguments) != `{"command":"ls -la"}` {
			t.Fatalf("tool arguments mutated externally: %q", string(item.ToolCall.Arguments))
		}
	}
}

func TestReducerRepeatedMessageIDsAcrossRuns(t *testing.T) {
	r := NewReducer(fixedClock(time.Unix(0, 0)))
	for _, prompt := range []string{"first", "second"} {
		r.AppendUserMessage(prompt, nil, "")
		r.Apply(agent.AgentStartEvent{SessionID: "s1"})
		r.Apply(agent.ThinkingDeltaEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "plan " + prompt})
		r.Apply(agent.MessageDeltaEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "partial"})
		r.Apply(agent.MessageEndEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "answer " + prompt})
		r.Apply(agent.UsageEvent{
			TurnID: "turn-1", MessageID: "msg-1", Provider: "provider-" + prompt, Model: "model-" + prompt,
			Usage: agent.Usage{OutputTokens: 3},
		})
		r.Apply(agent.AgentSettledEvent{Reason: "completed"})
	}

	snap := r.Snapshot()
	if len(snap.Items) != 6 || snap.Usage.TotalOutputTokens != 6 {
		t.Fatalf("expected two complete runs, got %+v", snap)
	}
	for i, prompt := range []string{"first", "second"} {
		user, thought, reply := snap.Items[3*i], snap.Items[3*i+1], snap.Items[3*i+2]
		if user.User == nil || user.User.Text != prompt || thought.Thinking == nil ||
			thought.Thinking.Text != "plan "+prompt || thought.Thinking.Streaming {
			t.Fatalf("unexpected user or thinking for %q: %+v, %+v", prompt, user.User, thought.Thinking)
		}
		want := AssistantItem{Text: "answer " + prompt, Provider: "provider-" + prompt, Model: "model-" + prompt}
		if reply.Assistant == nil || *reply.Assistant != want {
			t.Fatalf("reply for %q = %+v, want %+v", prompt, reply.Assistant, want)
		}
	}
	if snap.Items[1].ID == snap.Items[4].ID || snap.Items[2].ID == snap.Items[5].ID {
		t.Fatal("different runs reused live row IDs")
	}
}

func TestReducerToolOnlyMessageEndSkipsBlankBubble(t *testing.T) {
	r := NewReducer(fixedClock(time.Unix(0, 0)))
	r.Apply(agent.AgentStartEvent{SessionID: "s1"})
	r.Apply(agent.MessageEndEvent{TurnID: "turn-1", MessageID: "msg-1", Text: "keep me"})
	r.Apply(agent.AgentSettledEvent{Reason: "completed"})

	r.Apply(agent.AgentStartEvent{SessionID: "s1"})
	patches := r.Apply(agent.MessageEndEvent{TurnID: "turn-1", MessageID: "msg-1", Text: ""})
	if len(patches) != 0 {
		t.Fatalf("expected no blank assistant bubble, got %+v", patches)
	}
	r.Apply(agent.UsageEvent{TurnID: "turn-1", MessageID: "msg-1", Model: "tool-model"})
	items := r.Snapshot().Items
	if len(items) != 1 || items[0].Assistant == nil || items[0].Assistant.Text != "keep me" || items[0].Assistant.Model != "" {
		t.Fatalf("tool-only run changed previous reply: %+v", items)
	}
}

func TestReducerFallbackEmptyTurnAndMessageIDs(t *testing.T) {
	r := NewReducer(fixedClock(time.Unix(0, 0)))
	p1 := r.Apply(agent.ThinkingDeltaEvent{Text: "hmm"})
	p2 := r.Apply(agent.MessageDeltaEvent{Text: "hi"})
	p3 := r.Apply(agent.MessageEndEvent{Text: "hello"})
	if !strings.HasPrefix(p1[0].Item.ID, "thinking:seq-") {
		t.Fatalf("expected fallback thinking id, got %q", p1[0].Item.ID)
	}
	if !strings.HasPrefix(p2[1].Item.ID, "assistant:seq-") {
		t.Fatalf("expected fallback assistant id, got %q", p2[1].Item.ID)
	}
	if p3[0].Item.ID != p2[1].Item.ID || p3[0].Item.Assistant.Text != "hello" {
		t.Fatalf("expected fallback assistant updated on MessageEnd, got %+v", p3)
	}
}

func TestReducerApprovalDeniedAndAborted(t *testing.T) {
	r := NewReducer(fixedClock(time.Unix(0, 0)))
	r.Apply(agent.ToolExecutionStartEvent{ToolCallID: "tc-d", ToolName: "write"})
	r.Apply(agent.ApprovalRequiredEvent{ApprovalID: "apr-d", ToolCallID: "tc-d", ToolName: "write"})
	p := r.Apply(agent.ApprovalResolvedEvent{ApprovalID: "apr-d", ToolCallID: "tc-d", ToolName: "write", Allowed: false, Reason: "no"})
	if p[0].Item.Approval.Status != ApprovalDenied || p[1].Item.ToolCall.Status != ToolError || !p[1].Item.ToolCall.IsError {
		t.Fatalf("expected denied approval and tool error: %+v", p)
	}

	r.Apply(agent.ToolExecutionStartEvent{ToolCallID: "tc-a", ToolName: "bash"})
	r.Apply(agent.ApprovalRequiredEvent{ApprovalID: "apr-a", ToolCallID: "tc-a", ToolName: "bash"})
	p = r.Apply(agent.ApprovalResolvedEvent{ApprovalID: "apr-a", ToolCallID: "tc-a", ToolName: "bash", Allowed: false, Reason: "aborted"})
	if p[0].Item.Approval.Status != ApprovalAborted {
		t.Fatalf("expected aborted approval: %+v", p)
	}
}

func TestReducerCompactionErrorAndResetDeepCopy(t *testing.T) {
	r := NewReducer(fixedClock(time.Unix(0, 0)))
	p := r.Apply(agent.CompactionEndEvent{ErrorMessage: "boom"})
	if len(p) != 1 || p[0].Item.Notice.Level != NoticeWarning || p[0].Item.Notice.Body != "boom" {
		t.Fatalf("unexpected compaction error patch: %+v", p)
	}

	orig := Snapshot{
		Items: []Item{{
			ID:   "user:1",
			Kind: ItemUser,
			User: &UserItem{Text: "hi", Images: []ImageRef{{Data: "orig", MIMEType: "image/png"}}},
		}},
	}
	resetPatches := r.Reset(orig)
	if len(resetPatches) != 1 || resetPatches[0].Op != OpReset {
		t.Fatalf("unexpected reset patch: %+v", resetPatches)
	}
	orig.Items[0].User.Text = "mutated"
	orig.Items[0].User.Images[0].Data = "mutated"
	if got := r.Snapshot().Items[0].User; got.Text != "hi" || got.Images[0].Data != "orig" {
		t.Fatalf("Reset did not deep copy snapshot: %+v", got)
	}
}

func TestComputeUsageRatiosBoundaries(t *testing.T) {
	// Zero denominator
	u := UsageSnapshot{}
	ComputeUsageRatios(&u, "openai", "")
	if u.HasCacheActivity || u.CacheHitRatio != 0 || u.ContextUsageRatio != 0 {
		t.Fatalf("expected zeros, got %+v", u)
	}

	// OpenAI convention: prompt tokens already include cached tokens
	u = UsageSnapshot{
		TotalInputTokens:     200,
		TotalCacheReadTokens: 150,
		ContextUsedTokens:    1500,
		ContextWindowTokens:  1000, // clamped to 1
	}
	ComputeUsageRatios(&u, "openai", "")
	if !u.HasCacheActivity || math.Abs(u.CacheHitRatio-0.75) > 1e-9 || u.ContextUsageRatio != 1 {
		t.Fatalf("unexpected openai ratios: %+v", u)
	}

	// Cache read > input falls back to max(input, cacheRead) => 1.0
	u = UsageSnapshot{TotalInputTokens: 10, TotalCacheReadTokens: 50}
	ComputeUsageRatios(&u, "openai", "")
	if u.CacheHitRatio != 1 {
		t.Fatalf("expected clamped cache ratio 1, got %+v", u)
	}

	// Anthropic convention: denominator = input + cacheRead + cacheWrite
	u = UsageSnapshot{TotalInputTokens: 100, TotalCacheReadTokens: 200, TotalCacheWriteTokens: 100}
	ComputeUsageRatios(&u, "anthropic", "")
	if !u.HasCacheActivity || math.Abs(u.CacheHitRatio-0.5) > 1e-9 {
		t.Fatalf("expected anthropic cache ratio 0.5, got %+v", u)
	}

	// ApplyContextWindow
	ApplyContextWindow(&u, 2000)
	if u.ContextWindowTokens != 2000 {
		t.Fatalf("expected context window 2000, got %+v", u)
	}
}

func TestFromTranscriptLosslessReplay(t *testing.T) {
	if _, err := FromTranscript(nil, nil); err == nil {
		t.Fatal("expected error for nil transcript")
	}

	t0 := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	tr := &session.Transcript{
		Header: session.Header{ID: "s1", Model: "m1"},
		Entries: []session.Entry{
			{
				ID:        "e1",
				Timestamp: t0,
				Type:      session.EntryTypeMessage,
				Message: &session.Message{
					Role: session.RoleUser,
					Content: []session.ContentBlock{
						{Type: session.ContentTypeText, Text: "Look at this"},
						{Type: session.ContentTypeImage, Data: "imgdata", MimeType: "image/jpeg"},
					},
				},
			},
			{
				ID:        "e2",
				ParentID:  "e1",
				Timestamp: t0.Add(time.Second),
				Type:      session.EntryTypeMessage,
				Message: &session.Message{
					Role:     session.RoleAssistant,
					Provider: "anthropic",
					API:      "anthropic",
					Model:    "claude",
					Content: []session.ContentBlock{
						{Type: session.ContentTypeThinking, Thinking: "plan"},
						{Type: session.ContentTypeText, Text: "running"},
						{Type: session.ContentTypeToolCall, ID: "call-1", Name: "bash", Arguments: json.RawMessage(`{"command":"pwd"}`)},
						{Type: session.ContentTypeToolCall, ID: "call-2", Name: "read", Arguments: json.RawMessage(`{"path":"a.go"}`)},
					},
					Usage: &session.MessageUsage{
						InputTokens:      100,
						OutputTokens:     40,
						CacheReadTokens:  200,
						CacheWriteTokens: 100,
						EstimatedCostUSD: 0.05,
					},
					StopReason: "aborted",
				},
			},
			{
				ID:        "e3",
				ParentID:  "e2",
				Timestamp: t0.Add(2 * time.Second),
				Type:      session.EntryTypeMessage,
				Message: &session.Message{
					Role:       session.RoleToolResult,
					ToolCallID: "call-1",
					ToolName:   "bash",
					IsError:    true,
					Content:    []session.ContentBlock{{Type: session.ContentTypeText, Text: "exit 1"}},
				},
			},
			{
				ID:        "e4",
				ParentID:  "e3",
				Timestamp: t0.Add(3 * time.Second),
				Type:      session.EntryTypeMessage,
				Message: &session.Message{
					Role:       session.RoleToolResult,
					ToolCallID: "call-orphan",
					ToolName:   "grep",
					Content:    []session.ContentBlock{{Type: session.ContentTypeText, Text: "matched"}},
				},
			},
			{
				ID:        "e5",
				ParentID:  "e4",
				Timestamp: t0.Add(4 * time.Second),
				Type:      session.EntryTypeCompaction,
				Compaction: &session.CompactionData{
					Summary:      "summary",
					TokensBefore: 9000,
				},
			},
			{
				ID:        "e6",
				ParentID:  "e5",
				Timestamp: t0.Add(5 * time.Second),
				Type:      session.EntryTypeUsage,
				Usage: &session.UsageEntryData{
					InputTokens:      50,
					OutputTokens:     10,
					EstimatedCostUSD: 0.01,
				},
			},
		},
	}

	snap, err := FromTranscript(tr, nil)
	if err != nil {
		t.Fatalf("FromTranscript failed: %v", err)
	}
	if len(snap.Items) != 7 {
		t.Fatalf("expected 7 timeline items, got %d: %+v", len(snap.Items), snap.Items)
	}
	if snap.Items[0].User.Text != "Look at this" || len(snap.Items[0].User.Images) != 1 {
		t.Fatalf("unexpected user item: %+v", snap.Items[0])
	}
	if snap.Items[1].Kind != ItemThinking || snap.Items[1].Thinking.Text != "plan" {
		t.Fatalf("unexpected thinking item: %+v", snap.Items[1])
	}
	if snap.Items[2].Kind != ItemAssistant || snap.Items[2].Assistant.Provider != "anthropic" {
		t.Fatalf("unexpected assistant item: %+v", snap.Items[2])
	}
	if snap.Items[3].ToolCall.Status != ToolError || !snap.Items[3].ToolCall.IsError || snap.Items[3].ToolCall.FinalOutput != "exit 1" {
		t.Fatalf("unexpected call-1 tool item: %+v", snap.Items[3].ToolCall)
	}
	if snap.Items[4].ToolCall.Status != ToolError || snap.Items[4].ToolCall.FinalOutput != "无返回结果" {
		t.Fatalf("expected unmatched aborted tool call error: %+v", snap.Items[4].ToolCall)
	}
	if snap.Items[5].ToolCall.ToolCallID != "call-orphan" || snap.Items[5].ToolCall.FinalOutput != "matched" {
		t.Fatalf("expected orphan tool result preserved: %+v", snap.Items[5].ToolCall)
	}
	if snap.Items[6].Kind != ItemNotice || snap.Items[6].Notice.Kind != NoticeCompaction || !strings.Contains(snap.Items[6].Notice.Body, "9000") {
		t.Fatalf("unexpected compaction notice: %+v", snap.Items[6])
	}
	if snap.Usage.TotalInputTokens != 150 || snap.Usage.TotalOutputTokens != 50 || math.Abs(snap.Usage.TotalCostUSD-0.06) > 1e-9 {
		t.Fatalf("unexpected usage totals: %+v", snap.Usage)
	}
	if snap.Usage.ContextUsedTokens != 440 {
		t.Fatalf("expected anthropic context used 440, got %d", snap.Usage.ContextUsedTokens)
	}
}

func TestMixedProviderCacheHitRatioLiveAndReplay(t *testing.T) {
	// Order 1: Anthropic (input=100, read=100 -> prompt=200), then OpenAI (input=100, read=50 -> prompt=100).
	// Total read=150 / total prompt=300 => 0.5 regardless of provider order.
	r1 := NewReducer(fixedClock(time.Unix(0, 0)))
	r1.Apply(agent.UsageEvent{Provider: "anthropic", Usage: agent.Usage{InputTokens: 100, CacheReadTokens: 100}})
	r1.Apply(agent.UsageEvent{Provider: "openai", Usage: agent.Usage{InputTokens: 100, CacheReadTokens: 50}})
	u1 := r1.Snapshot().Usage
	if !u1.HasCacheActivity || u1.TotalPromptTokens != 300 || math.Abs(u1.CacheHitRatio-0.5) > 1e-9 {
		t.Fatalf("anthropic->openai cache ratio mismatch: %+v", u1)
	}

	// Order 2: OpenAI then Anthropic (with CacheWriteTokens > 0) must still give 150 / 350.
	r2 := NewReducer(fixedClock(time.Unix(0, 0)))
	r2.Apply(agent.UsageEvent{Provider: "openai", Usage: agent.Usage{InputTokens: 100, CacheReadTokens: 50}})
	r2.Apply(agent.UsageEvent{Provider: "anthropic", Usage: agent.Usage{InputTokens: 100, CacheReadTokens: 100, CacheWriteTokens: 50}})
	u2 := r2.Snapshot().Usage
	want := 150.0 / 350.0
	if !u2.HasCacheActivity || u2.TotalPromptTokens != 350 || math.Abs(u2.CacheHitRatio-want) > 1e-9 {
		t.Fatalf("openai->anthropic cache ratio mismatch: got %+v want %v", u2, want)
	}

	// Replay matches live order 1.
	tr := &session.Transcript{
		Entries: []session.Entry{
			{
				ID:   "a1",
				Type: session.EntryTypeMessage,
				Message: &session.Message{
					Role:     session.RoleAssistant,
					Provider: "anthropic",
					API:      "anthropic",
					Usage:    &session.MessageUsage{InputTokens: 100, CacheReadTokens: 100},
				},
			},
			{
				ID:       "a2",
				ParentID: "a1",
				Type:     session.EntryTypeMessage,
				Message: &session.Message{
					Role:     session.RoleAssistant,
					Provider: "openai",
					API:      "openai",
					Usage:    &session.MessageUsage{InputTokens: 100, CacheReadTokens: 50},
				},
			},
		},
	}
	replayed, err := FromTranscript(tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Usage.TotalPromptTokens != u1.TotalPromptTokens || math.Abs(replayed.Usage.CacheHitRatio-u1.CacheHitRatio) > 1e-9 {
		t.Fatalf("replay mixed-provider mismatch: replay=%+v live=%+v", replayed.Usage, u1)
	}
}
