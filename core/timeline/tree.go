package timeline

import (
	"sort"
	"strings"
	"time"

	"github.com/sparrow-agent/sparrow-agent/session"
)

const maxTreePreviewRunes = 80

// BranchSibling describes one direct child branch at a divergence point.
type BranchSibling struct {
	EntryID   string    `json:"entryId"`
	LeafID    string    `json:"leafId"`
	Preview   string    `json:"preview,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Active    bool      `json:"active"`
}

// BranchPoint represents a fork point where multiple visible message siblings
// share the same effective parent entry (ParentEntryID == "" represents root divergence).
type BranchPoint struct {
	ParentEntryID string          `json:"parentEntryId,omitempty"`
	ActiveEntryID string          `json:"activeEntryId"`
	ActiveIndex   int             `json:"activeIndex"`
	Siblings      []BranchSibling `json:"siblings"`
}

// TreeNode is one flattened row rendered in the global branch tree dialog.
type TreeNode struct {
	EntryID       string    `json:"entryId"`
	ParentID      string    `json:"parentId,omitempty"`
	EntryType     string    `json:"entryType"`
	Role          string    `json:"role,omitempty"`
	Preview       string    `json:"preview,omitempty"`
	Timestamp     time.Time `json:"timestamp"`
	Depth         int       `json:"depth"`
	IsLeaf        bool      `json:"isLeaf"`
	OnActivePath  bool      `json:"onActivePath"`
	ChildrenCount int       `json:"childrenCount"`
}

// TreeSnapshot captures the full navigable tree topology for a session.
type TreeSnapshot struct {
	CurrentLeafID     string                   `json:"currentLeafId,omitempty"`
	BranchPoints      map[string]BranchPoint   `json:"branchPoints,omitempty"`
	ExtraBranchPoints map[string][]BranchPoint `json:"extraBranchPoints,omitempty"`
	Nodes             []TreeNode               `json:"nodes,omitempty"`
	LeafCount         int                      `json:"leafCount"`
}

// BranchPointsFor returns all navigable branch points anchored at entryID in
// deterministic outermost-to-innermost order.
func (ts TreeSnapshot) BranchPointsFor(entryID string) []BranchPoint {
	if entryID == "" {
		return nil
	}
	var out []BranchPoint
	if extras := ts.ExtraBranchPoints[entryID]; len(extras) > 0 {
		out = append(out, extras...)
	}
	if bp, ok := ts.BranchPoints[entryID]; ok && len(bp.Siblings) > 1 {
		out = append(out, bp)
	}
	return out
}

// EntryBinding maps a live timeline item back to its persisted JSONL entry IDs.
type EntryBinding struct {
	EntryID       string `json:"entryId"`
	ParentEntryID string `json:"parentEntryId,omitempty"`
}

// CloneTreeSnapshot returns a deep copy of ts.
func CloneTreeSnapshot(ts TreeSnapshot) TreeSnapshot {
	out := TreeSnapshot{
		CurrentLeafID: ts.CurrentLeafID,
		LeafCount:     ts.LeafCount,
	}
	if len(ts.BranchPoints) > 0 {
		out.BranchPoints = make(map[string]BranchPoint, len(ts.BranchPoints))
		for k, bp := range ts.BranchPoints {
			cp := bp
			if len(bp.Siblings) > 0 {
				cp.Siblings = append([]BranchSibling(nil), bp.Siblings...)
			}
			out.BranchPoints[k] = cp
		}
	}
	if len(ts.ExtraBranchPoints) > 0 {
		out.ExtraBranchPoints = make(map[string][]BranchPoint, len(ts.ExtraBranchPoints))
		for k, list := range ts.ExtraBranchPoints {
			cpList := make([]BranchPoint, len(list))
			for i, bp := range list {
				cp := bp
				if len(bp.Siblings) > 0 {
					cp.Siblings = append([]BranchSibling(nil), bp.Siblings...)
				}
				cpList[i] = cp
			}
			out.ExtraBranchPoints[k] = cpList
		}
	}
	if len(ts.Nodes) > 0 {
		out.Nodes = append([]TreeNode(nil), ts.Nodes...)
	}
	return out
}

// BuildTree builds a deterministic navigable tree snapshot from tr relative to
// activeLeafID. When activeLeafID is empty, tr.LeafID (or the last entry) is used.
func BuildTree(tr *session.Transcript, activeLeafID string) TreeSnapshot {
	return BuildTreeAtLeaf(tr, activeLeafID, true)
}

// BuildTreeAtLeaf builds a deterministic navigable tree snapshot from tr.
// When useLatestIfEmpty is false and activeLeafID == "", the session is treated
// as positioned at the empty root (no active path) while preserving all nodes.
func BuildTreeAtLeaf(tr *session.Transcript, activeLeafID string, useLatestIfEmpty bool) TreeSnapshot {
	if tr == nil || len(tr.Entries) == 0 {
		return TreeSnapshot{CurrentLeafID: activeLeafID}
	}

	leafID := activeLeafID
	if leafID == "" && useLatestIfEmpty {
		leafID = tr.LeafID
		if leafID == "" {
			leafID = tr.Entries[len(tr.Entries)-1].ID
		}
	}

	byID := make(map[string]session.Entry, len(tr.Entries))
	children := make(map[string][]session.Entry, len(tr.Entries))
	for _, e := range tr.Entries {
		byID[e.ID] = e
		children[e.ParentID] = append(children[e.ParentID], e)
	}
	for pid := range children {
		list := children[pid]
		sort.SliceStable(list, func(i, j int) bool {
			if !list[i].Timestamp.Equal(list[j].Timestamp) {
				return list[i].Timestamp.Before(list[j].Timestamp)
			}
			return list[i].ID < list[j].ID
		})
		children[pid] = list
	}

	var activePath []session.Entry
	if leafID != "" {
		activePath = session.PathToLeaf(tr.Entries, leafID)
	}
	onActive := make(map[string]bool, len(activePath))
	for _, e := range activePath {
		onActive[e.ID] = true
	}

	// Precompute node depth over the real entry graph for deterministic fork ordering.
	depthOf := make(map[string]int, len(tr.Entries))
	depthOf[""] = 0
	var assignDepth func(pid string, d int)
	depthSeen := make(map[string]bool, len(tr.Entries))
	assignDepth = func(pid string, d int) {
		for _, k := range children[pid] {
			if depthSeen[k.ID] {
				continue
			}
			depthSeen[k.ID] = true
			depthOf[k.ID] = d + 1
			assignDepth(k.ID, d+1)
		}
	}
	assignDepth("", 0)

	// Precompute real leaf count and latest descendant leaf per entry.
	leafCount := 0
	for _, e := range tr.Entries {
		if len(children[e.ID]) == 0 {
			leafCount++
		}
	}

	type leafInfo struct {
		id string
		ts time.Time
	}
	memoLeaf := make(map[string]leafInfo, len(tr.Entries))
	visiting := make(map[string]bool)
	var latestLeaf func(id string) leafInfo
	latestLeaf = func(id string) leafInfo {
		if info, ok := memoLeaf[id]; ok {
			return info
		}
		if visiting[id] {
			e := byID[id]
			return leafInfo{id: id, ts: e.Timestamp}
		}
		visiting[id] = true
		defer delete(visiting, id)

		kids := children[id]
		if len(kids) == 0 {
			e := byID[id]
			info := leafInfo{id: id, ts: e.Timestamp}
			memoLeaf[id] = info
			return info
		}
		var best leafInfo
		for i, k := range kids {
			cand := latestLeaf(k.ID)
			if i == 0 || cand.ts.After(best.ts) || cand.ts.Equal(best.ts) {
				best = cand
			}
		}
		memoLeaf[id] = best
		return best
	}

	// Resolve first visible entry descending from an entry (piercing metadata nodes).
	// When preferActive is true, descend along the active path first so the
	// branch point is always anchored to a row mounted on the active timeline.
	var firstVisibleInSubtree func(id string, preferActive bool) (session.Entry, bool)
	vis := make(map[string]bool)
	firstVisibleInSubtree = func(id string, preferActive bool) (session.Entry, bool) {
		if vis[id] {
			return session.Entry{}, false
		}
		vis[id] = true
		defer delete(vis, id)

		e, ok := byID[id]
		if !ok {
			return session.Entry{}, false
		}
		if isVisibleTreeEntry(e) {
			return e, true
		}
		kids := children[id]
		if preferActive {
			for _, k := range kids {
				if onActive[k.ID] || subtreeHasActive(k.ID, children, onActive) {
					if found, ok := firstVisibleInSubtree(k.ID, true); ok {
						return found, true
					}
				}
			}
		}
		for _, k := range kids {
			if found, ok := firstVisibleInSubtree(k.ID, false); ok {
				return found, true
			}
		}
		return session.Entry{}, false
	}

	// Sort fork parent keys deterministically by (depth ASC, parentID ASC) so
	// nested metadata forks always resolve in outermost-to-innermost order.
	parentIDs := make([]string, 0, len(children))
	for pid, kids := range children {
		if len(kids) >= 2 {
			parentIDs = append(parentIDs, pid)
		}
	}
	sort.Slice(parentIDs, func(i, j int) bool {
		di, dj := depthOf[parentIDs[i]], depthOf[parentIDs[j]]
		if di != dj {
			return di < dj
		}
		return parentIDs[i] < parentIDs[j]
	})

	// Build branch points at any real parentID with >= 2 visible child subtrees.
	var branchPoints map[string]BranchPoint
	var extraBranchPoints map[string][]BranchPoint
	for _, pid := range parentIDs {
		kids := children[pid]
		type candBranch struct {
			rawID   string
			visible session.Entry
			leafID  string
			active  bool
		}
		var cands []candBranch
		for _, k := range kids {
			// Check whether subtree contains the active path first.
			isAct := onActive[k.ID] || subtreeHasActive(k.ID, children, onActive)
			visEntry, ok := firstVisibleInSubtree(k.ID, isAct)
			if !ok {
				continue
			}
			if !isAct && onActive[visEntry.ID] {
				isAct = true
			}
			lf := latestLeaf(k.ID)
			cands = append(cands, candBranch{
				rawID:   k.ID,
				visible: visEntry,
				leafID:  lf.id,
				active:  isAct,
			})
		}
		if len(cands) < 2 {
			continue
		}
		activeIdx := -1
		for i, c := range cands {
			if c.active {
				activeIdx = i
				break
			}
		}
		if activeIdx < 0 {
			continue
		}
		siblings := make([]BranchSibling, len(cands))
		for i, c := range cands {
			siblings[i] = BranchSibling{
				EntryID:   c.visible.ID,
				LeafID:    c.leafID,
				Preview:   entryPreview(c.visible),
				Timestamp: c.visible.Timestamp,
				Active:    i == activeIdx,
			}
		}
		if branchPoints == nil {
			branchPoints = make(map[string]BranchPoint)
		}
		activeEntryID := cands[activeIdx].visible.ID
		bp := BranchPoint{
			ParentEntryID: pid,
			ActiveEntryID: activeEntryID,
			ActiveIndex:   activeIdx,
			Siblings:      siblings,
		}
		if prev, exists := branchPoints[activeEntryID]; exists {
			if extraBranchPoints == nil {
				extraBranchPoints = make(map[string][]BranchPoint)
			}
			extraBranchPoints[activeEntryID] = append(extraBranchPoints[activeEntryID], prev)
		}
		branchPoints[activeEntryID] = bp
	}

	// Build flattened DFS Nodes list over visible entries.
	var nodes []TreeNode
	seen := make(map[string]bool, len(tr.Entries))
	var walk func(parentID string, depth int)
	walk = func(parentID string, depth int) {
		for _, e := range children[parentID] {
			if seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			if isVisibleTreeEntry(e) {
				visKids := countVisibleDescendants(e.ID, children)
				nodes = append(nodes, TreeNode{
					EntryID:       e.ID,
					ParentID:      e.ParentID,
					EntryType:     string(e.Type),
					Role:          entryRole(e),
					Preview:       entryPreview(e),
					Timestamp:     e.Timestamp,
					Depth:         depth,
					IsLeaf:        len(children[e.ID]) == 0,
					OnActivePath:  onActive[e.ID],
					ChildrenCount: visKids,
				})
				walk(e.ID, depth+1)
				continue
			}
			walk(e.ID, depth)
		}
	}
	walk("", 0)

	// Guard against orphaned entries whose ParentID is missing from byID.
	for _, e := range tr.Entries {
		if seen[e.ID] {
			continue
		}
		if e.ParentID != "" {
			if _, ok := byID[e.ParentID]; !ok {
				seen[e.ID] = true
				if isVisibleTreeEntry(e) {
					nodes = append(nodes, TreeNode{
						EntryID:       e.ID,
						ParentID:      e.ParentID,
						EntryType:     string(e.Type),
						Role:          entryRole(e),
						Preview:       entryPreview(e),
						Timestamp:     e.Timestamp,
						Depth:         0,
						IsLeaf:        len(children[e.ID]) == 0,
						OnActivePath:  onActive[e.ID],
						ChildrenCount: countVisibleDescendants(e.ID, children),
					})
					walk(e.ID, 1)
				} else {
					walk(e.ID, 0)
				}
			}
		}
	}

	return TreeSnapshot{
		CurrentLeafID:     leafID,
		BranchPoints:      branchPoints,
		ExtraBranchPoints: extraBranchPoints,
		Nodes:             nodes,
		LeafCount:         leafCount,
	}
}

func isVisibleTreeEntry(e session.Entry) bool {
	switch e.Type {
	case session.EntryTypeMessage:
		if e.Message == nil {
			return false
		}
		return e.Message.Role == session.RoleUser || e.Message.Role == session.RoleAssistant
	case session.EntryTypeCompaction, session.EntryTypeBranchSummary:
		return true
	default:
		return false
	}
}

func entryRole(e session.Entry) string {
	if e.Type == session.EntryTypeMessage && e.Message != nil {
		return string(e.Message.Role)
	}
	return ""
}

func entryPreview(e session.Entry) string {
	switch e.Type {
	case session.EntryTypeMessage:
		if e.Message == nil {
			return ""
		}
		var hasImage bool
		var hasToolCall bool
		for _, b := range e.Message.Content {
			switch b.Type {
			case session.ContentTypeText:
				if t := compactPreview(b.Text, maxTreePreviewRunes); t != "" {
					return t
				}
			case session.ContentTypeImage:
				hasImage = true
			case session.ContentTypeToolCall:
				hasToolCall = true
			}
		}
		if hasImage {
			return "[图片]"
		}
		if hasToolCall {
			return "[工具调用]"
		}
		for _, b := range e.Message.Content {
			if b.Type == session.ContentTypeThinking {
				if t := compactPreview(b.Thinking, maxTreePreviewRunes); t != "" {
					return "[思考] " + t
				}
			}
		}
		return ""
	case session.EntryTypeCompaction:
		if e.Compaction != nil {
			if t := compactPreview(e.Compaction.Summary, maxTreePreviewRunes); t != "" {
				return t
			}
		}
		return "历史上下文已压缩"
	case session.EntryTypeBranchSummary:
		if e.BranchSummary != nil {
			if t := compactPreview(e.BranchSummary.Summary, maxTreePreviewRunes); t != "" {
				return t
			}
		}
		return "分支切换摘要"
	default:
		return ""
	}
}

func compactPreview(s string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(s), " ")
	if collapsed == "" {
		return ""
	}
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func subtreeHasActive(rootID string, children map[string][]session.Entry, onActive map[string]bool) bool {
	stack := []string{rootID}
	visited := make(map[string]bool)
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if visited[id] {
			continue
		}
		visited[id] = true
		if onActive[id] {
			return true
		}
		for _, k := range children[id] {
			stack = append(stack, k.ID)
		}
	}
	return false
}

func countVisibleDescendants(id string, children map[string][]session.Entry) int {
	count := 0
	var walk func(pid string)
	visited := make(map[string]bool)
	walk = func(pid string) {
		for _, k := range children[pid] {
			if visited[k.ID] {
				continue
			}
			visited[k.ID] = true
			if isVisibleTreeEntry(k) {
				count++
				continue
			}
			walk(k.ID)
		}
	}
	walk(id)
	return count
}
