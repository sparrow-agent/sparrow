package timeline

// Len marks the start of a run without copying the timeline or its images.
func (r *Reducer) Len() int { return len(r.items) }

// RestoreFollowUps fills gaps left by SDK-internal follow-ups at settlement.
// Match only this run, consuming one occurrence per live message (including
// queued inputs). Keep approvals, notices and the live IDs of existing rows.
func (r *Reducer) RestoreFollowUps(start int, replay []Item, fresh map[string]bool) *Patch {
	if start < 0 || start > len(r.items) {
		return nil
	}
	users := map[string]int{}
	for _, it := range r.items[start:] {
		if it.Kind == ItemUser {
			k, _ := itemMatchKey(it)
			users[k]++
		}
	}
	// Walk assistant blocks in order. Identical replies in different turns
	// are distinct anchors even when SyncEntryIDs cannot bind them uniquely.
	insert := map[int][]Item{}
	pos := start
	var pending []Item
	for _, it := range replay {
		if !fresh[it.EntryID] {
			continue
		}
		if it.Kind == ItemUser {
			k, _ := itemMatchKey(it)
			if users[k] > 0 {
				users[k]--
				continue
			}
			pending = append(pending, it)
			continue
		}
		if it.Kind != ItemAssistant && it.Kind != ItemThinking && it.Kind != ItemToolCall {
			continue
		}
		for j := pos; j < len(r.items); j++ {
			live := r.items[j]
			if live.Kind != it.Kind {
				continue
			}
			if it.Kind == ItemToolCall && (it.ToolCall == nil || live.ToolCall == nil || it.ToolCall.ToolCallID != live.ToolCall.ToolCallID) {
				continue
			}
			if len(pending) > 0 {
				insert[j] = pending
				pending = nil
			}
			pos = j + 1
			break
		}
	}
	if len(pending) > 0 {
		insert[len(r.items)] = pending
	}
	if len(insert) == 0 {
		return nil
	}
	snap := r.snapshotLocked()
	snap.Items = make([]Item, 0, len(r.items)+len(insert))
	for i, it := range r.items {
		snap.Items = append(snap.Items, insert[i]...)
		snap.Items = append(snap.Items, it)
	}
	snap.Items = append(snap.Items, insert[len(r.items)]...)
	return &r.Reset(snap)[0]
}
