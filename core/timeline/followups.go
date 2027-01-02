package timeline

import "slices"

// Len marks the start of a run without copying the timeline or its images.
func (r *Reducer) Len() int { return len(r.items) }

// RestoreFollowUps reconciles a run in which the SDK delivered reminders
// internally. Only the persisted branch establishes user identity and order.
// A queued row can have identical text to a reminder even when the queued
// input never reached the model. Never infer its entry from that text.
func (r *Reducer) RestoreFollowUps(start int, replay []Item, fresh map[string]bool) *Patch {
	if start < 0 || start > len(r.items) {
		return nil
	}
	live := r.items[start:]
	confirmed := make(map[string]Item)
	var blocks []Item
	for _, it := range live {
		if it.Kind != ItemUser {
			blocks = append(blocks, it)
		} else if it.EntryID != "" {
			confirmed[it.EntryID] = it
		}
	}
	// Retain live-only details (approvals, notices, tool state and partial
	// replies). Place persisted users before their following response blocks.
	var rows, pending []Item
	pos := 0
	for _, it := range replay {
		if !fresh[it.EntryID] {
			continue
		}
		if it.Kind == ItemUser {
			if known, ok := confirmed[it.EntryID]; ok {
				it = known
			}
			pending = append(pending, it)
			continue
		}
		if it.Kind != ItemAssistant && it.Kind != ItemThinking && it.Kind != ItemToolCall {
			continue
		}
		for j := pos; j < len(blocks); j++ {
			block := blocks[j]
			if block.Kind != it.Kind {
				continue
			}
			if it.Kind == ItemToolCall && (it.ToolCall == nil || block.ToolCall == nil || it.ToolCall.ToolCallID != block.ToolCall.ToolCallID) {
				continue
			}
			rows = append(rows, blocks[pos:j]...)
			rows = append(rows, pending...)
			pending = nil
			rows = append(rows, block)
			pos = j + 1
			break
		}
	}
	rows = append(rows, pending...)
	rows = append(rows, blocks[pos:]...)
	if slices.EqualFunc(live, rows, func(a, b Item) bool { return a.ID == b.ID && a.EntryID == b.EntryID }) {
		return nil
	}
	snap := r.snapshotLocked()
	snap.Items = append(r.items[:start:start], rows...)
	return &r.Reset(snap)[0]
}
