package timeline

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
)

// Reducer converts live agent.Event values into incremental timeline Patches.
// Reducer is not concurrency-safe; callers must serialize access.
type Reducer struct {
	clock func() time.Time

	items   []Item
	idIndex map[string]int
	usage   UsageSnapshot
	queue   QueueState
	leafID  string
	tree    TreeSnapshot

	lastProvider             string
	seq                      uint64
	runSeq                   uint64
	activeThinkingFallbackID string
	activeAssistFallbackID   string
	activeCompactionNoticeID string
}

// NewReducer creates a new Reducer using clock for item timestamps.
// If clock is nil, time.Now is used.
func NewReducer(clock func() time.Time) *Reducer {
	if clock == nil {
		clock = time.Now
	}
	return &Reducer{
		clock:   clock,
		idIndex: make(map[string]int),
	}
}

// Reset replaces all reducer state with a deep copy of s and emits a single OpReset patch.
func (r *Reducer) Reset(s Snapshot) []Patch {
	cloned := CloneSnapshot(s)
	r.items = cloned.Items
	r.idIndex = make(map[string]int, len(r.items))
	for i := range r.items {
		r.idIndex[r.items[i].ID] = i
	}
	r.usage = cloned.Usage
	r.queue = cloned.Queue
	r.leafID = cloned.LeafID
	r.tree = cloned.Tree
	r.activeThinkingFallbackID = ""
	r.activeAssistFallbackID = ""
	r.activeCompactionNoticeID = ""
	snapCopy := CloneSnapshot(r.snapshotLocked())
	return []Patch{{
		Op:       OpReset,
		Snapshot: &snapCopy,
		Usage:    r.usage,
		Queue:    r.queue,
	}}
}

// AppendUserMessage appends a user message item and returns its OpAppend patch.
func (r *Reducer) AppendUserMessage(text string, images []ImageRef, queued string) Patch {
	return r.AppendUser(UserItem{Text: text, Images: images, Queued: queued})
}

// AppendUser preserves the SDK text part boundary for subsequent branch edits.
func (r *Reducer) AppendUser(user UserItem) Patch {
	id := r.nextID("user")
	user.Images = append([]ImageRef(nil), user.Images...)
	item := Item{
		ID:        id,
		Kind:      ItemUser,
		Timestamp: r.now(),
		User:      &user,
	}
	return r.appendItem(item)
}

// AppendNotice appends a system notice item and returns its OpAppend patch.
func (r *Reducer) AppendNotice(level NoticeLevel, kind NoticeKind, title, body string) Patch {
	item := Item{
		ID:        r.nextID("notice"),
		Kind:      ItemNotice,
		Timestamp: r.now(),
		Notice: &NoticeItem{
			Level: level,
			Kind:  kind,
			Title: title,
			Body:  body,
		},
	}
	return r.appendItem(item)
}

// Snapshot returns a deep copy of the current timeline state.
func (r *Reducer) Snapshot() Snapshot {
	return CloneSnapshot(r.snapshotLocked())
}

func (r *Reducer) snapshotLocked() Snapshot {
	return Snapshot{
		Items:  r.items,
		Usage:  r.usage,
		Queue:  r.queue,
		LeafID: r.leafID,
		Tree:   r.tree,
	}
}

// SyncEntryIDs binds persisted JSONL EntryID/ParentEntryID values from replayed
// items onto the reducer's unbound live items without replacing or reordering
// items. Existing confirmed bindings are preserved. Unbound items are matched
// backwards from the tail with content verification so unpersisted local rows
// (e.g. from an aborted Send) can never steal IDs from subsequent persisted entries.
// It returns a map of timeline Item.ID -> EntryBinding for bound items.
func (r *Reducer) SyncEntryIDs(replayed []Item, leafID string, tree TreeSnapshot) map[string]EntryBinding {
	r.leafID = leafID
	r.tree = CloneTreeSnapshot(tree)

	bindings := make(map[string]EntryBinding, len(replayed))
	toolByCallID := make(map[string]EntryBinding)
	boundIDs := make(map[string]bool)
	// Track already-bound (EntryID, contentKey) occurrences so confirmed blocks
	// (including individual blocks of a multi-block assistant entry) are
	// consumed before building candidate pools for unbound live items.
	boundBlockCounts := make(map[string]int)

	for i := range r.items {
		it := r.items[i]
		if it.EntryID == "" {
			continue
		}
		boundIDs[it.EntryID] = true
		bindings[it.ID] = EntryBinding{
			EntryID:       it.EntryID,
			ParentEntryID: it.ParentEntryID,
		}
		if it.Kind != ItemToolCall {
			if k, ok := itemMatchKey(it); ok {
				boundBlockCounts[it.EntryID+"\x00"+k]++
			}
		}
	}

	type candEntry struct {
		binding EntryBinding
		key     string
	}
	buckets := make(map[ItemKind][]candEntry)
	for _, it := range replayed {
		if it.EntryID == "" {
			continue
		}
		b := EntryBinding{EntryID: it.EntryID, ParentEntryID: it.ParentEntryID}
		if it.Kind == ItemToolCall {
			if it.ToolCall != nil && it.ToolCall.ToolCallID != "" {
				toolByCallID[it.ToolCall.ToolCallID] = b
			}
			continue
		}
		k, ok := itemMatchKey(it)
		if !ok {
			continue
		}
		bk := it.EntryID + "\x00" + k
		if n := boundBlockCounts[bk]; n > 0 {
			boundBlockCounts[bk] = n - 1
			continue
		}
		if it.Kind == ItemUser && boundIDs[it.EntryID] {
			continue
		}
		buckets[it.Kind] = append(buckets[it.Kind], candEntry{binding: b, key: k})
	}

	// First pass: bind all tool calls by unique ToolCallID.
	for i := range r.items {
		it := &r.items[i]
		if it.Kind != ItemToolCall || it.EntryID != "" || it.ToolCall == nil || it.ToolCall.ToolCallID == "" {
			continue
		}
		if b, ok := toolByCallID[it.ToolCall.ToolCallID]; ok {
			it.EntryID = b.EntryID
			it.ParentEntryID = b.ParentEntryID
			bindings[it.ID] = b
			boundIDs[b.EntryID] = true
		}
	}

	// Second pass: bind remaining unbound items ONLY when the full content key
	// (including SHA-256 digests of attached images) appears uniquely in both
	// unbound live items and unbound replayed entries. Ambiguous duplicates stay
	// unbound so Fork/Edit actions never target the wrong entry.
	liveCounts := make(map[string]int)
	for i := range r.items {
		it := &r.items[i]
		if it.EntryID != "" || it.Kind == ItemToolCall {
			continue
		}
		if k, ok := itemMatchKey(*it); ok {
			liveCounts[k]++
		}
	}
	replayCounts := make(map[string]int)
	replayByKey := make(map[string]EntryBinding)
	for kind, list := range buckets {
		for _, cand := range list {
			if kind == ItemUser && boundIDs[cand.binding.EntryID] {
				continue
			}
			replayCounts[cand.key]++
			replayByKey[cand.key] = cand.binding
		}
	}

	for i := range r.items {
		it := &r.items[i]
		if it.EntryID != "" || it.Kind == ItemToolCall {
			continue
		}
		k, ok := itemMatchKey(*it)
		if !ok {
			continue
		}
		if liveCounts[k] != 1 || replayCounts[k] != 1 {
			continue
		}
		b, found := replayByKey[k]
		if !found || (it.Kind == ItemUser && boundIDs[b.EntryID]) {
			continue
		}
		it.EntryID = b.EntryID
		it.ParentEntryID = b.ParentEntryID
		bindings[it.ID] = b
		boundIDs[b.EntryID] = true
	}
	return bindings
}

func itemMatchKey(it Item) (string, bool) {
	switch it.Kind {
	case ItemUser:
		if it.User == nil {
			return "", false
		}
		h := sha256.New()
		for _, img := range it.User.Images {
			_, _ = h.Write([]byte(img.MIMEType))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(img.Data))
			_, _ = h.Write([]byte{0})
		}
		imgDigest := hex.EncodeToString(h.Sum(nil))
		return fmt.Sprintf("u:%d:%s:%s", len(it.User.Images), imgDigest, strings.TrimSpace(it.User.Text)), true
	case ItemAssistant:
		if it.Assistant == nil {
			return "", false
		}
		return "a:" + strings.TrimSpace(it.Assistant.Text), true
	case ItemThinking:
		if it.Thinking == nil {
			return "", false
		}
		return "t:" + strings.TrimSpace(it.Thinking.Text), true
	case ItemNotice:
		if it.Notice == nil {
			return "", false
		}
		switch it.Notice.Kind {
		case NoticeCompaction, NoticeBranchSummary:
			return fmt.Sprintf("n:%s:%s", it.Notice.Kind, strings.TrimSpace(it.Notice.Body)), true
		default:
			return "", false
		}
	default:
		return "", false
	}
}

// Apply consumes one agent.Event and returns the resulting incremental patches.
func (r *Reducer) Apply(ev agent.Event) []Patch {
	if ev == nil {
		return nil
	}
	switch e := ev.(type) {
	case agent.AgentStartEvent:
		return r.applyAgentStart()
	case agent.ThinkingDeltaEvent:
		return r.applyThinkingDelta(e)
	case agent.MessageDeltaEvent:
		return r.applyMessageDelta(e)
	case agent.MessageEndEvent:
		return r.applyMessageEnd(e)
	case agent.ToolExecutionStartEvent:
		return r.applyToolStart(e)
	case agent.ToolExecutionUpdateEvent:
		return r.applyToolUpdate(e)
	case agent.ToolExecutionEndEvent:
		return r.applyToolEnd(e)
	case agent.SubagentUpdateEvent:
		return r.applySubagentUpdate(e)
	case agent.ApprovalRequiredEvent:
		return r.applyApprovalRequired(e)
	case agent.ApprovalResolvedEvent:
		return r.applyApprovalResolved(e)
	case agent.UsageEvent:
		return r.applyUsage(e)
	case agent.CompactionStartEvent:
		return r.applyCompactionStart(e)
	case agent.CompactionEndEvent:
		return r.applyCompactionEnd(e)
	case agent.QueueUpdateEvent:
		return r.applyQueueUpdate(e)
	case agent.ErrorEvent:
		return r.applyError(e)
	case agent.AgentEndEvent:
		return r.applyAgentEnd()
	case agent.AgentSettledEvent:
		return r.applyAgentSettled(e)
	default:
		return nil
	}
}

func (r *Reducer) applyAgentStart() []Patch {
	// The SDK restarts TurnID and MessageID for each run, while idIndex
	// retains earlier runs and their persisted entry bindings.
	r.runSeq++
	r.activeThinkingFallbackID = ""
	r.activeAssistFallbackID = ""
	r.activeCompactionNoticeID = ""
	r.queue = QueueState{}
	return nil
}

func (r *Reducer) applyThinkingDelta(ev agent.ThinkingDeltaEvent) []Patch {
	id := r.thinkingID(ev.TurnID, ev.MessageID, true)
	now := r.now()
	if idx, ok := r.idIndex[id]; ok {
		item := &r.items[idx]
		if item.Thinking == nil {
			item.Thinking = &ThinkingItem{StartedAt: now}
		}
		item.Thinking.Text += ev.Text
		item.Thinking.Streaming = true
		return []Patch{r.updatePatch(item)}
	}
	item := Item{
		ID:        id,
		Kind:      ItemThinking,
		TurnID:    ev.TurnID,
		MessageID: ev.MessageID,
		Timestamp: now,
		Thinking: &ThinkingItem{
			Text:      ev.Text,
			Streaming: true,
			StartedAt: now,
		},
	}
	return []Patch{r.appendItem(item)}
}

func (r *Reducer) applyMessageDelta(ev agent.MessageDeltaEvent) []Patch {
	var patches []Patch
	now := r.now()

	if p, closed := r.closeThinkingFor(ev.TurnID, ev.MessageID, now); closed {
		patches = append(patches, p)
	}

	id := r.assistantID(ev.TurnID, ev.MessageID, true)
	if idx, ok := r.idIndex[id]; ok {
		item := &r.items[idx]
		if item.Assistant == nil {
			item.Assistant = &AssistantItem{}
		}
		item.Assistant.Text += ev.Text
		item.Assistant.Streaming = true
		patches = append(patches, r.updatePatch(item))
		return patches
	}
	item := Item{
		ID:        id,
		Kind:      ItemAssistant,
		TurnID:    ev.TurnID,
		MessageID: ev.MessageID,
		Timestamp: now,
		Assistant: &AssistantItem{
			Text:      ev.Text,
			Streaming: true,
		},
	}
	patches = append(patches, r.appendItem(item))
	return patches
}

func (r *Reducer) applyMessageEnd(ev agent.MessageEndEvent) []Patch {
	var patches []Patch
	now := r.now()

	if p, closed := r.closeThinkingFor(ev.TurnID, ev.MessageID, now); closed {
		patches = append(patches, p)
	}

	id := r.assistantID(ev.TurnID, ev.MessageID, false)
	if id != "" {
		if idx, ok := r.idIndex[id]; ok {
			item := &r.items[idx]
			if item.Assistant == nil {
				item.Assistant = &AssistantItem{}
			}
			// MessageEndEvent.Text is authoritative per agent/events.go.
			item.Assistant.Text = ev.Text
			item.Assistant.Streaming = false
			patches = append(patches, r.updatePatch(item))
		} else if ev.Text != "" {
			item := Item{
				ID:        id,
				Kind:      ItemAssistant,
				TurnID:    ev.TurnID,
				MessageID: ev.MessageID,
				Timestamp: now,
				Assistant: &AssistantItem{
					Text:      ev.Text,
					Streaming: false,
				},
			}
			patches = append(patches, r.appendItem(item))
		}
	} else if ev.Text != "" {
		id = r.nextID("assistant")
		item := Item{
			ID:        id,
			Kind:      ItemAssistant,
			TurnID:    ev.TurnID,
			MessageID: ev.MessageID,
			Timestamp: now,
			Assistant: &AssistantItem{
				Text:      ev.Text,
				Streaming: false,
			},
		}
		patches = append(patches, r.appendItem(item))
	}

	r.activeThinkingFallbackID = ""
	r.activeAssistFallbackID = ""
	return patches
}

func (r *Reducer) applyToolStart(ev agent.ToolExecutionStartEvent) []Patch {
	id := "tool:" + ev.ToolCallID
	now := r.now()
	if idx, ok := r.idIndex[id]; ok {
		item := &r.items[idx]
		if item.ToolCall == nil {
			item.ToolCall = &ToolCallItem{ToolCallID: ev.ToolCallID}
		}
		item.ToolCall.ToolName = ev.ToolName
		item.ToolCall.Arguments = cloneRaw(ev.Arguments)
		item.ToolCall.Status = ToolRunning
		if item.ToolCall.StartedAt.IsZero() {
			item.ToolCall.StartedAt = now
		}
		return []Patch{r.updatePatch(item)}
	}
	item := Item{
		ID:        id,
		Kind:      ItemToolCall,
		TurnID:    ev.TurnID,
		MessageID: ev.MessageID,
		Timestamp: now,
		ToolCall: &ToolCallItem{
			ToolCallID: ev.ToolCallID,
			ToolName:   ev.ToolName,
			Arguments:  cloneRaw(ev.Arguments),
			Status:     ToolRunning,
			StartedAt:  now,
		},
	}
	return []Patch{r.appendItem(item)}
}

func (r *Reducer) applyToolUpdate(ev agent.ToolExecutionUpdateEvent) []Patch {
	id := "tool:" + ev.ToolCallID
	now := r.now()
	output := formatToolResult(ev.Result)
	if idx, ok := r.idIndex[id]; ok {
		item := &r.items[idx]
		if item.ToolCall == nil {
			item.ToolCall = &ToolCallItem{ToolCallID: ev.ToolCallID, ToolName: ev.ToolName, Status: ToolRunning, StartedAt: now}
		}
		if item.ToolCall.ToolName == "" {
			item.ToolCall.ToolName = ev.ToolName
		}
		item.ToolCall.PartialOutput = output
		return []Patch{r.updatePatch(item)}
	}
	item := Item{
		ID:        id,
		Kind:      ItemToolCall,
		TurnID:    ev.TurnID,
		MessageID: ev.MessageID,
		Timestamp: now,
		ToolCall: &ToolCallItem{
			ToolCallID:    ev.ToolCallID,
			ToolName:      ev.ToolName,
			PartialOutput: output,
			Status:        ToolRunning,
			StartedAt:     now,
		},
	}
	return []Patch{r.appendItem(item)}
}

func (r *Reducer) applyToolEnd(ev agent.ToolExecutionEndEvent) []Patch {
	id := "tool:" + ev.ToolCallID
	now := r.now()
	output := formatToolResult(ev.Result)
	status := ToolCompleted
	if ev.IsError {
		status = ToolError
	}
	if idx, ok := r.idIndex[id]; ok {
		item := &r.items[idx]
		if item.ToolCall == nil {
			item.ToolCall = &ToolCallItem{ToolCallID: ev.ToolCallID, ToolName: ev.ToolName, StartedAt: now}
		}
		if item.ToolCall.ToolName == "" {
			item.ToolCall.ToolName = ev.ToolName
		}
		item.ToolCall.FinalOutput = output
		item.ToolCall.IsError = ev.IsError
		item.ToolCall.Status = status
		item.ToolCall.ResultMatched = !ev.IsError && (ev.ToolName == "" || ev.ToolName == item.ToolCall.ToolName)
		item.ToolCall.EndedAt = now
		return []Patch{r.updatePatch(item)}
	}
	item := Item{
		ID:        id,
		Kind:      ItemToolCall,
		TurnID:    ev.TurnID,
		MessageID: ev.MessageID,
		Timestamp: now,
		ToolCall: &ToolCallItem{
			ToolCallID:  ev.ToolCallID,
			ToolName:    ev.ToolName,
			FinalOutput: output,
			IsError:     ev.IsError,
			Status:      status,
			StartedAt:   now,
			EndedAt:     now,
		},
	}
	return []Patch{r.appendItem(item)}
}

func (r *Reducer) applySubagentUpdate(ev agent.SubagentUpdateEvent) []Patch {
	id := "tool:" + ev.ToolCallID
	now := r.now()
	if idx, ok := r.idIndex[id]; ok {
		item := &r.items[idx]
		if item.ToolCall == nil {
			item.ToolCall = &ToolCallItem{ToolCallID: ev.ToolCallID, Status: ToolRunning, StartedAt: now}
		}
		item.ToolCall.SubagentActivity = ev.Activity
		item.ToolCall.SubagentTokens = ev.Tokens
		return []Patch{r.updatePatch(item)}
	}
	toolName := ev.Description
	if toolName == "" {
		toolName = "subagent"
	}
	item := Item{
		ID:        id,
		Kind:      ItemToolCall,
		TurnID:    ev.TurnID,
		Timestamp: now,
		ToolCall: &ToolCallItem{
			ToolCallID:       ev.ToolCallID,
			ToolName:         toolName,
			SubagentActivity: ev.Activity,
			SubagentTokens:   ev.Tokens,
			Status:           ToolRunning,
			StartedAt:        now,
		},
	}
	return []Patch{r.appendItem(item)}
}

func (r *Reducer) applyApprovalRequired(ev agent.ApprovalRequiredEvent) []Patch {
	var patches []Patch
	now := r.now()
	if idx, ok := r.idIndex["tool:"+ev.ToolCallID]; ok {
		item := &r.items[idx]
		if item.ToolCall != nil {
			item.ToolCall.Status = ToolAwaitingApproval
			patches = append(patches, r.updatePatch(item))
		}
	}

	apID := "approval:" + ev.ApprovalID
	if idx, ok := r.idIndex[apID]; ok {
		item := &r.items[idx]
		item.Approval = &ApprovalItem{
			ApprovalID: ev.ApprovalID,
			ToolCallID: ev.ToolCallID,
			ToolName:   ev.ToolName,
			Summary:    ev.Summary,
			Arguments:  cloneRaw(ev.Arguments),
			WorkingDir: ev.WorkingDir,
			Status:     ApprovalPending,
		}
		patches = append(patches, r.updatePatch(item))
		return patches
	}

	item := Item{
		ID:        apID,
		Kind:      ItemApproval,
		TurnID:    ev.TurnID,
		Timestamp: now,
		Approval: &ApprovalItem{
			ApprovalID: ev.ApprovalID,
			ToolCallID: ev.ToolCallID,
			ToolName:   ev.ToolName,
			Summary:    ev.Summary,
			Arguments:  cloneRaw(ev.Arguments),
			WorkingDir: ev.WorkingDir,
			Status:     ApprovalPending,
		},
	}
	patches = append(patches, r.appendItem(item))
	return patches
}

func (r *Reducer) applyApprovalResolved(ev agent.ApprovalResolvedEvent) []Patch {
	var patches []Patch
	now := r.now()
	status := ApprovalDenied
	if ev.Allowed {
		status = ApprovalAllowed
	} else if ev.Reason == "aborted" {
		status = ApprovalAborted
	}

	apID := "approval:" + ev.ApprovalID
	if idx, ok := r.idIndex[apID]; ok {
		item := &r.items[idx]
		if item.Approval == nil {
			item.Approval = &ApprovalItem{
				ApprovalID: ev.ApprovalID,
				ToolCallID: ev.ToolCallID,
				ToolName:   ev.ToolName,
			}
		}
		item.Approval.Status = status
		item.Approval.Scope = ev.Scope
		item.Approval.Reason = ev.Reason
		patches = append(patches, r.updatePatch(item))
	} else {
		item := Item{
			ID:        apID,
			Kind:      ItemApproval,
			TurnID:    ev.TurnID,
			Timestamp: now,
			Approval: &ApprovalItem{
				ApprovalID: ev.ApprovalID,
				ToolCallID: ev.ToolCallID,
				ToolName:   ev.ToolName,
				Status:     status,
				Scope:      ev.Scope,
				Reason:     ev.Reason,
			},
		}
		patches = append(patches, r.appendItem(item))
	}

	if idx, ok := r.idIndex["tool:"+ev.ToolCallID]; ok {
		item := &r.items[idx]
		if item.ToolCall != nil && item.ToolCall.Status == ToolAwaitingApproval {
			if ev.Allowed {
				item.ToolCall.Status = ToolRunning
			} else {
				item.ToolCall.Status = ToolError
				item.ToolCall.IsError = true
			}
			patches = append(patches, r.updatePatch(item))
		}
	}
	return patches
}

func (r *Reducer) applyUsage(ev agent.UsageEvent) []Patch {
	if ev.Usage.ContextUsedTokens > 0 {
		r.usage.ContextUsedTokens = ev.Usage.ContextUsedTokens
	}
	if ev.Usage.ContextWindowTokens > 0 {
		r.usage.ContextWindowTokens = ev.Usage.ContextWindowTokens
	}
	provider := ev.Provider
	if provider != "" {
		r.lastProvider = provider
	} else {
		provider = r.lastProvider
	}
	AccumulateUsage(
		&r.usage,
		ev.Usage.InputTokens,
		ev.Usage.OutputTokens,
		ev.Usage.CacheReadTokens,
		ev.Usage.CacheWriteTokens,
		ev.Usage.EstimatedCostUSD,
		provider,
		"",
	)

	if ev.Source == "" && (ev.TurnID != "" || ev.MessageID != "") {
		id := r.assistantID(ev.TurnID, ev.MessageID, false)
		if idx, ok := r.idIndex[id]; ok {
			item := &r.items[idx]
			if item.Assistant != nil {
				if ev.Provider != "" {
					item.Assistant.Provider = ev.Provider
				}
				if ev.Model != "" {
					item.Assistant.Model = ev.Model
				}
				return []Patch{r.updatePatch(item)}
			}
		}
	}
	return []Patch{{
		Op:    OpUpdate,
		Usage: r.usage,
		Queue: r.queue,
	}}
}

func (r *Reducer) applyCompactionStart(ev agent.CompactionStartEvent) []Patch {
	id := r.nextID("notice")
	r.activeCompactionNoticeID = id
	item := Item{
		ID:        id,
		Kind:      ItemNotice,
		Timestamp: r.now(),
		Notice: &NoticeItem{
			Level: NoticeInfo,
			Kind:  NoticeCompaction,
			Title: "正在压缩上下文…",
			Body:  fmt.Sprintf("压缩前约 %d tokens (%s)", ev.TokensBefore, ev.Reason),
		},
	}
	return []Patch{r.appendItem(item)}
}

func (r *Reducer) applyCompactionEnd(ev agent.CompactionEndEvent) []Patch {
	level := NoticeInfo
	title := "上下文压缩完成"
	body := fmt.Sprintf("%d → %d tokens（摘要 %d 条，保留 %d 条）",
		ev.TokensBefore, ev.TokensAfter, ev.SummarizedCount, ev.KeptCount)
	if ev.ErrorMessage != "" {
		level = NoticeWarning
		title = "上下文压缩失败"
		body = ev.ErrorMessage
	}

	noticeID := r.activeCompactionNoticeID
	r.activeCompactionNoticeID = ""
	if noticeID != "" {
		if idx, ok := r.idIndex[noticeID]; ok {
			item := &r.items[idx]
			item.Notice = &NoticeItem{
				Level: level,
				Kind:  NoticeCompaction,
				Title: title,
				Body:  body,
			}
			return []Patch{r.updatePatch(item)}
		}
	}
	return []Patch{r.AppendNotice(level, NoticeCompaction, title, body)}
}

func (r *Reducer) applyQueueUpdate(ev agent.QueueUpdateEvent) []Patch {
	r.queue.SteerCount = ev.SteerCount
	r.queue.FollowUpCount = ev.FollowUpCount
	return []Patch{{
		Op:    OpUpdate,
		Usage: r.usage,
		Queue: r.queue,
	}}
}

func (r *Reducer) applyError(ev agent.ErrorEvent) []Patch {
	level := NoticeError
	if ev.Recoverable {
		level = NoticeWarning
	}
	title := "运行错误"
	if ev.Code != "" {
		title = fmt.Sprintf("运行错误 (%s)", ev.Code)
	}
	return []Patch{r.AppendNotice(level, NoticeErrorKind, title, ev.Message)}
}

func (r *Reducer) applyAgentEnd() []Patch {
	now := r.now()
	patches := r.finalizeStreaming(now)
	r.activeThinkingFallbackID = ""
	r.activeAssistFallbackID = ""
	return patches
}

func (r *Reducer) applyAgentSettled(ev agent.AgentSettledEvent) []Patch {
	now := r.now()

	if ev.Usage.ContextWindowTokens > 0 {
		r.usage.ContextWindowTokens = ev.Usage.ContextWindowTokens
	}
	if ev.Usage.ContextUsedTokens > 0 {
		r.usage.ContextUsedTokens = ev.Usage.ContextUsedTokens
	}
	ComputeUsageRatios(&r.usage, r.lastProvider, "")

	r.queue = QueueState{}
	r.activeThinkingFallbackID = ""
	r.activeAssistFallbackID = ""
	r.activeCompactionNoticeID = ""

	patches := r.finalizeStreaming(now)

	for i := range r.items {
		item := &r.items[i]
		if item.Kind == ItemApproval && item.Approval != nil && item.Approval.Status == ApprovalPending {
			item.Approval.Status = ApprovalAborted
			if item.Approval.Reason == "" {
				item.Approval.Reason = "aborted"
			}
			patches = append(patches, r.updatePatch(item))
		}
		if item.Kind == ItemToolCall && item.ToolCall != nil && item.ToolCall.Status == ToolAwaitingApproval {
			item.ToolCall.Status = ToolError
			item.ToolCall.IsError = true
			if item.ToolCall.EndedAt.IsZero() {
				item.ToolCall.EndedAt = now
			}
			patches = append(patches, r.updatePatch(item))
		}
	}

	switch ev.Reason {
	case "aborted":
		patches = append(patches, r.AppendNotice(NoticeInfo, NoticeAbort, "已中止本次生成", ""))
	case "error":
		if ev.Error != "" {
			patches = append(patches, r.AppendNotice(NoticeError, NoticeErrorKind, "运行失败", ev.Error))
		}
	}

	if len(patches) == 0 {
		patches = append(patches, Patch{
			Op:    OpUpdate,
			Usage: r.usage,
			Queue: r.queue,
		})
	}
	return patches
}

func (r *Reducer) finalizeStreaming(now time.Time) []Patch {
	var patches []Patch
	for i := range r.items {
		item := &r.items[i]
		switch item.Kind {
		case ItemThinking:
			if item.Thinking != nil && item.Thinking.Streaming {
				item.Thinking.Streaming = false
				item.Thinking.EndedAt = now
				patches = append(patches, r.updatePatch(item))
			}
		case ItemAssistant:
			if item.Assistant != nil && item.Assistant.Streaming {
				item.Assistant.Streaming = false
				patches = append(patches, r.updatePatch(item))
			}
		}
	}
	return patches
}

func (r *Reducer) closeThinkingFor(turnID, messageID string, now time.Time) (Patch, bool) {
	id := r.thinkingID(turnID, messageID, false)
	if id == "" {
		return Patch{}, false
	}
	idx, ok := r.idIndex[id]
	if !ok {
		return Patch{}, false
	}
	item := &r.items[idx]
	if item.Thinking == nil || !item.Thinking.Streaming {
		return Patch{}, false
	}
	item.Thinking.Streaming = false
	item.Thinking.EndedAt = now
	return r.updatePatch(item), true
}

func (r *Reducer) thinkingID(turnID, messageID string, createFallback bool) string {
	if turnID != "" || messageID != "" {
		return fmt.Sprintf("thinking:run-%d:%s:%s", r.runSeq, turnID, messageID)
	}
	if r.activeThinkingFallbackID == "" && createFallback {
		r.activeThinkingFallbackID = r.nextID("thinking")
	}
	return r.activeThinkingFallbackID
}

func (r *Reducer) assistantID(turnID, messageID string, createFallback bool) string {
	if turnID != "" || messageID != "" {
		return fmt.Sprintf("assistant:run-%d:%s:%s", r.runSeq, turnID, messageID)
	}
	if r.activeAssistFallbackID == "" && createFallback {
		r.activeAssistFallbackID = r.nextID("assistant")
	}
	return r.activeAssistFallbackID
}

func (r *Reducer) appendItem(item Item) Patch {
	r.idIndex[item.ID] = len(r.items)
	r.items = append(r.items, item)
	cloned := CloneItem(item)
	return Patch{
		Op:    OpAppend,
		Item:  &cloned,
		Usage: r.usage,
		Queue: r.queue,
	}
}

func (r *Reducer) updatePatch(item *Item) Patch {
	cloned := CloneItem(*item)
	return Patch{
		Op:    OpUpdate,
		Item:  &cloned,
		Usage: r.usage,
		Queue: r.queue,
	}
}

func (r *Reducer) nextID(prefix string) string {
	r.seq++
	return fmt.Sprintf("%s:seq-%d", prefix, r.seq)
}

func (r *Reducer) now() time.Time {
	return r.clock()
}

func formatToolResult(res agent.ToolResult) string {
	var b strings.Builder
	for _, block := range res.Content {
		switch block.Type {
		case agent.ToolResultContentText:
			b.WriteString(block.Text)
		case agent.ToolResultContentImage:
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			mime := block.MIMEType
			if mime == "" {
				mime = "image/*"
			}
			fmt.Fprintf(&b, "[image: %s]", mime)
		}
	}
	return b.String()
}
