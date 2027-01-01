// Package timeline defines UI-facing conversation timeline items, usage
// snapshots, incremental event reducers, and historical transcript replay.
package timeline

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
)

// ItemKind identifies the concrete payload variant stored in an Item.
type ItemKind string

const (
	// ItemUser represents a user-authored prompt or queued steer/follow-up message.
	ItemUser ItemKind = "user"
	// ItemThinking represents assistant reasoning output.
	ItemThinking ItemKind = "thinking"
	// ItemAssistant represents assistant visible text output.
	ItemAssistant ItemKind = "assistant"
	// ItemToolCall represents a tool invocation and its progress/result.
	ItemToolCall ItemKind = "tool_call"
	// ItemApproval represents an inline tool approval prompt and its resolution.
	ItemApproval ItemKind = "approval"
	// ItemNotice represents a system notice such as compaction, conflict, abort, or error.
	ItemNotice ItemKind = "notice"
)

// ToolStatus reports the lifecycle state of a ToolCallItem.
type ToolStatus string

const (
	// ToolRunning indicates the tool is currently executing.
	ToolRunning ToolStatus = "running"
	// ToolAwaitingApproval indicates the tool is paused waiting on user approval.
	ToolAwaitingApproval ToolStatus = "awaiting_approval"
	// ToolCompleted indicates the tool finished successfully.
	ToolCompleted ToolStatus = "completed"
	// ToolError indicates the tool failed, was denied, or was aborted.
	ToolError ToolStatus = "error"
)

// ApprovalStatus reports the resolution state of an ApprovalItem.
type ApprovalStatus string

const (
	// ApprovalPending indicates the approval request is waiting for a user decision.
	ApprovalPending ApprovalStatus = "pending"
	// ApprovalAllowed indicates the user approved the tool execution.
	ApprovalAllowed ApprovalStatus = "allowed"
	// ApprovalDenied indicates the user denied the tool execution.
	ApprovalDenied ApprovalStatus = "denied"
	// ApprovalAborted indicates the approval request was canceled due to abort/settlement.
	ApprovalAborted ApprovalStatus = "aborted"
)

// NoticeLevel indicates visual severity for a NoticeItem.
type NoticeLevel string

const (
	// NoticeInfo marks informational notices such as compaction completion.
	NoticeInfo NoticeLevel = "info"
	// NoticeWarning marks non-fatal warnings such as recoverable errors or external conflicts.
	NoticeWarning NoticeLevel = "warning"
	// NoticeError marks terminal error notices.
	NoticeError NoticeLevel = "error"
)

// NoticeKind classifies the origin of a NoticeItem.
type NoticeKind string

const (
	// NoticeCompaction indicates a context compaction start/end/history notice.
	NoticeCompaction NoticeKind = "compaction"
	// NoticeConflict indicates an optimistic concurrency conflict detected on disk.
	NoticeConflict NoticeKind = "conflict"
	// NoticeQueue indicates a queue-related notice.
	NoticeQueue NoticeKind = "queue"
	// NoticeErrorKind indicates a runtime or terminal error notice.
	NoticeErrorKind NoticeKind = "error"
	// NoticeAbort indicates that the active run was aborted.
	NoticeAbort NoticeKind = "abort"
	// NoticeBranchSummary marks a summary of an abandoned branch persisted when
	// switching leaves with WithBranchSummary enabled.
	NoticeBranchSummary NoticeKind = "branch_summary"
)

// ImageRef references a base64-encoded image attached to a user message.
type ImageRef struct {
	Data     string `json:"data"`     // base64-encoded image bytes
	MIMEType string `json:"mimeType"` // e.g. image/png, image/jpeg
}

// UserItem holds payload data for an ItemUser timeline entry.
type UserItem struct {
	TerminalParts []string   `json:"terminalParts,omitempty"`
	ReferenceHint string     `json:"referenceHint,omitempty"`
	Text          string     `json:"text"`
	Images        []ImageRef `json:"images,omitempty"`
	Queued        string     `json:"queued,omitempty"` // "" | "steer" | "follow_up"
}

// ThinkingItem holds payload data for an ItemThinking timeline entry.
type ThinkingItem struct {
	Text      string    `json:"text"`
	Streaming bool      `json:"streaming"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt,omitzero"`
}

// AssistantItem holds payload data for an ItemAssistant timeline entry.
type AssistantItem struct {
	Text      string `json:"text"`
	Streaming bool   `json:"streaming"`
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
}

// ToolCallItem holds payload data for an ItemToolCall timeline entry.
type ToolCallItem struct {
	ResultEntry      string          `json:"-"`
	ResultMatched    bool            `json:"-"`
	History          bool            `json:"-"`
	SourceDir        string          `json:"-"`
	ToolCallID       string          `json:"toolCallId"`
	ToolName         string          `json:"toolName"`
	Arguments        json.RawMessage `json:"arguments,omitempty"`
	PartialOutput    string          `json:"partialOutput,omitempty"`
	FinalOutput      string          `json:"finalOutput,omitempty"`
	SubagentActivity string          `json:"subagentActivity,omitempty"`
	SubagentTokens   int             `json:"subagentTokens,omitempty"`
	Status           ToolStatus      `json:"status"`
	IsError          bool            `json:"isError,omitempty"`
	StartedAt        time.Time       `json:"startedAt"`
	EndedAt          time.Time       `json:"endedAt,omitzero"`
}

// ApprovalItem holds payload data for an ItemApproval timeline entry.
type ApprovalItem struct {
	ApprovalID string              `json:"approvalId"`
	ToolCallID string              `json:"toolCallId"`
	ToolName   string              `json:"toolName"`
	Summary    string              `json:"summary"`
	Arguments  json.RawMessage     `json:"arguments,omitempty"`
	WorkingDir string              `json:"workingDir"`
	Status     ApprovalStatus      `json:"status"`
	Scope      agent.ApprovalScope `json:"scope,omitempty"`
	Reason     string              `json:"reason,omitempty"`
}

// NoticeItem holds payload data for an ItemNotice timeline entry.
type NoticeItem struct {
	Level       NoticeLevel `json:"level"`
	Kind        NoticeKind  `json:"kind"`
	Title       string      `json:"title"`
	Body        string      `json:"body,omitempty"`
	FromEntryID string      `json:"fromEntryId,omitempty"`
}

// Item is a single renderable node in the conversation timeline.
type Item struct {
	ID            string    `json:"id"`
	EntryID       string    `json:"entryId,omitempty"`
	ParentEntryID string    `json:"parentEntryId,omitempty"`
	Kind          ItemKind  `json:"kind"`
	TurnID        string    `json:"turnId,omitempty"`
	MessageID     string    `json:"messageId,omitempty"`
	Timestamp     time.Time `json:"timestamp"`

	User      *UserItem      `json:"user,omitempty"`
	Thinking  *ThinkingItem  `json:"thinking,omitempty"`
	Assistant *AssistantItem `json:"assistant,omitempty"`
	ToolCall  *ToolCallItem  `json:"toolCall,omitempty"`
	Approval  *ApprovalItem  `json:"approval,omitempty"`
	Notice    *NoticeItem    `json:"notice,omitempty"`
}

// UsageSnapshot summarizes cumulative token/cost usage for the session and
// context window utilization from the most recent assistant message.
type UsageSnapshot struct {
	TotalInputTokens      int     `json:"totalInputTokens"`
	TotalOutputTokens     int     `json:"totalOutputTokens"`
	TotalCacheReadTokens  int     `json:"totalCacheReadTokens"`
	TotalCacheWriteTokens int     `json:"totalCacheWriteTokens"`
	TotalPromptTokens     int     `json:"totalPromptTokens,omitempty"` // per-usage normalized denominator for CacheHitRatio
	TotalCostUSD          float64 `json:"totalCostUsd"`

	ContextUsedTokens   int     `json:"contextUsedTokens"`
	ContextWindowTokens int     `json:"contextWindowTokens"`
	ContextUsageRatio   float64 `json:"contextUsageRatio"` // [0, 1]

	CacheHitRatio    float64 `json:"cacheHitRatio"` // [0, 1]
	HasCacheActivity bool    `json:"hasCacheActivity"`
}

// QueueState reflects pending steer and follow-up message counts for the active run.
type QueueState struct {
	SteerCount    int `json:"steerCount"`
	FollowUpCount int `json:"followUpCount"`
}

// PatchOp identifies the incremental mutation carried by a Patch.
type PatchOp string

const (
	// OpAppend appends a newly created Item to the timeline.
	OpAppend PatchOp = "append"
	// OpUpdate updates an existing Item and/or session Usage/Queue metadata.
	OpUpdate PatchOp = "update"
	// OpReset replaces the entire timeline with Snapshot.
	OpReset PatchOp = "reset"
)

// Patch is the minimal incremental update produced by Reducer.
// OpAppend and OpUpdate carry a deep-cloned Item; OpUpdate may leave Item nil
// when only Usage or Queue changed (e.g. QueueUpdateEvent, non-message
// UsageEvent, or terminal AgentSettledEvent queue reset). OpReset carries a
// full deep-cloned Snapshot.
type Patch struct {
	Op       PatchOp       `json:"op"`
	Item     *Item         `json:"item,omitempty"`
	Snapshot *Snapshot     `json:"snapshot,omitempty"`
	Usage    UsageSnapshot `json:"usage"`
	Queue    QueueState    `json:"queue"`
}

// Snapshot is a complete point-in-time view of a session's timeline.
type Snapshot struct {
	Items  []Item        `json:"items"`
	Usage  UsageSnapshot `json:"usage"`
	Queue  QueueState    `json:"queue"`
	LeafID string        `json:"leafId,omitempty"`
	Tree   TreeSnapshot  `json:"tree"`
}

// ApplyContextWindow sets ContextWindowTokens when window > 0 and recomputes
// ContextUsageRatio clamped to [0, 1].
func ApplyContextWindow(u *UsageSnapshot, window int) {
	if u == nil {
		return
	}
	if window > 0 {
		u.ContextWindowTokens = window
	}
	if u.ContextWindowTokens > 0 {
		u.ContextUsageRatio = clamp01(float64(u.ContextUsedTokens) / float64(u.ContextWindowTokens))
	} else {
		u.ContextUsageRatio = 0
	}
}

// NormalizedPromptTokens returns the prompt token denominator for one usage
// record according to the provider/API accounting convention.
func NormalizedPromptTokens(input, cacheRead, cacheWrite int, provider, api string) int {
	if isAnthropicAccounting(provider, api, cacheWrite) {
		// Anthropic input_tokens excludes cache read and cache write tokens.
		return input + cacheRead + cacheWrite
	}
	// OpenAI/Responses prompt_tokens already includes cached tokens.
	return max(input, cacheRead)
}

// AccumulateUsage adds one usage record to u using the record's own provider
// and API accounting convention, keeping CacheHitRatio accurate across model switches.
func AccumulateUsage(u *UsageSnapshot, input, output, cacheRead, cacheWrite int, cost float64, provider, api string) {
	if u == nil {
		return
	}
	u.TotalInputTokens += input
	u.TotalOutputTokens += output
	u.TotalCacheReadTokens += cacheRead
	u.TotalCacheWriteTokens += cacheWrite
	u.TotalCostUSD += cost
	u.TotalPromptTokens += NormalizedPromptTokens(input, cacheRead, cacheWrite, provider, api)
	ComputeUsageRatios(u, provider, api)
}

// ComputeUsageRatios updates ContextUsageRatio, CacheHitRatio, and
// HasCacheActivity on u. When TotalPromptTokens is populated via
// AccumulateUsage, that normalized cross-provider denominator is used; otherwise
// it falls back to the supplied provider/api convention.
func ComputeUsageRatios(u *UsageSnapshot, provider, api string) {
	if u == nil {
		return
	}
	if u.ContextWindowTokens > 0 {
		u.ContextUsageRatio = clamp01(float64(u.ContextUsedTokens) / float64(u.ContextWindowTokens))
	} else {
		u.ContextUsageRatio = 0
	}

	denom := u.TotalPromptTokens
	if denom <= 0 {
		denom = NormalizedPromptTokens(u.TotalInputTokens, u.TotalCacheReadTokens, u.TotalCacheWriteTokens, provider, api)
	}

	if denom > 0 && (u.TotalCacheReadTokens > 0 || u.TotalCacheWriteTokens > 0) {
		u.HasCacheActivity = true
		u.CacheHitRatio = clamp01(float64(u.TotalCacheReadTokens) / float64(denom))
	} else {
		u.HasCacheActivity = false
		u.CacheHitRatio = 0
	}
}

func isAnthropicAccounting(provider, api string, cacheWriteTokens int) bool {
	return strings.EqualFold(api, "anthropic") ||
		(api == "" && strings.EqualFold(provider, "anthropic")) ||
		cacheWriteTokens > 0
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// CloneItem returns a deep copy of item so callers cannot mutate reducer state.
func CloneItem(item Item) Item {
	out := item
	if item.User != nil {
		u := *item.User
		u.TerminalParts = append([]string(nil), item.User.TerminalParts...)
		if len(u.Images) > 0 {
			u.Images = append([]ImageRef(nil), item.User.Images...)
		}
		out.User = &u
	}
	if item.Thinking != nil {
		th := *item.Thinking
		out.Thinking = &th
	}
	if item.Assistant != nil {
		as := *item.Assistant
		out.Assistant = &as
	}
	if item.ToolCall != nil {
		tc := *item.ToolCall
		tc.Arguments = cloneRaw(item.ToolCall.Arguments)
		out.ToolCall = &tc
	}
	if item.Approval != nil {
		ap := *item.Approval
		ap.Arguments = cloneRaw(item.Approval.Arguments)
		out.Approval = &ap
	}
	if item.Notice != nil {
		n := *item.Notice
		out.Notice = &n
	}
	return out
}

// CloneSnapshot returns a deep copy of snap.
func CloneSnapshot(snap Snapshot) Snapshot {
	out := Snapshot{
		Usage:  snap.Usage,
		Queue:  snap.Queue,
		LeafID: snap.LeafID,
		Tree:   CloneTreeSnapshot(snap.Tree),
	}
	if len(snap.Items) > 0 {
		out.Items = make([]Item, len(snap.Items))
		for i, item := range snap.Items {
			out.Items[i] = CloneItem(item)
		}
	}
	return out
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}
