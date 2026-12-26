package state

import (
	"slices"

	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// BranchEditTarget holds metadata while the user is editing a historical user
// message to create a new sibling branch via the composer.
type BranchEditTarget struct {
	UserEntryID   string
	ParentEntryID string
	OriginalText  string
}

func (s *ChatState) applyTreeUpdateUI(upd *runner.TreeUpdate) {
	if upd == nil {
		return
	}
	for itemID, binding := range upd.EntryByID {
		if row, ok := s.rowIndex[itemID]; ok && binding.EntryID != "" {
			if row.EntryID.Peek() != binding.EntryID {
				row.EntryID.Set(binding.EntryID)
			}
		}
	}
	s.CurrentLeafID.Set(upd.LeafID)
	s.Tree.Set(timeline.CloneTreeSnapshot(upd.Tree))
	s.syncBranchesUI(upd.Tree)
}

// syncBranchesUI attaches each BranchPoint to exactly one representative row
// sharing its EntryID (user bubble, or the first ItemAssistant block, else the
// first row with that EntryID) so multi-block assistant turns show one switcher.
func (s *ChatState) syncBranchesUI(tree timeline.TreeSnapshot) {
	rows := s.Items.Peek()
	repByEntry := make(map[string]*TimelineRow, len(tree.BranchPoints))
	for _, r := range rows {
		eid := r.EntryID.Peek()
		if eid == "" {
			continue
		}
		cur, exists := repByEntry[eid]
		if !exists || (cur.Kind != timeline.ItemAssistant && r.Kind == timeline.ItemAssistant) {
			repByEntry[eid] = r
		}
	}

	for _, r := range rows {
		eid := r.EntryID.Peek()
		var target *timeline.BranchPoint
		if eid != "" && repByEntry[eid] == r {
			if bp, ok := tree.BranchPoints[eid]; ok && len(bp.Siblings) > 1 {
				cp := bp
				cp.Siblings = slices.Clone(bp.Siblings)
				target = &cp
			}
		}
		if !branchPointsEqual(r.Branch.Peek(), target) {
			r.Branch.Set(target)
		}
	}
}

func branchPointsEqual(a, b *timeline.BranchPoint) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.ParentEntryID != b.ParentEntryID || a.ActiveEntryID != b.ActiveEntryID || a.ActiveIndex != b.ActiveIndex || len(a.Siblings) != len(b.Siblings) {
		return false
	}
	for i := range a.Siblings {
		if a.Siblings[i] != b.Siblings[i] {
			return false
		}
	}
	return true
}

// IsSessionBusy reports whether the active session is executing, awaiting
// approval, compacting, or switching branches.
func (s *ChatState) IsSessionBusy() bool {
	return s.Status.Get().State != runner.StateIdle || s.BranchSwitching.Get()
}

// IsSessionBusyPeek is the non-reactive equivalent of IsSessionBusy.
func (s *ChatState) IsSessionBusyPeek() bool {
	return s.Status.Peek().State != runner.StateIdle || s.BranchSwitching.Peek()
}

// SwitchBranch switches the currently displayed session to targetLeafID on a
// background goroutine.
func (s *ChatState) SwitchBranch(targetLeafID string, withSummary bool) {
	if s.disposed.Load() || s.runner == nil {
		return
	}
	if s.BranchSwitching.Peek() {
		return
	}
	s.bufMu.Lock()
	if s.sessionGen != s.displayedGen || s.activeSessionID != s.displayedSessionID {
		s.bufMu.Unlock()
		return
	}
	sid := s.displayedSessionID
	gen := s.displayedGen
	beforeReload := s.reloadedCount
	s.bufMu.Unlock()
	if sid == "" {
		return
	}

	s.BranchSwitching.Set(true)
	go func() {
		snap, err := s.runner.SwitchBranch(s.baseCtx, sid, targetLeafID, withSummary)
		if err != nil {
			errText := err.Error()
			s.postUI(gen, func() {
				s.BranchSwitching.Set(false)
				if c := s.uiContext(); c != nil {
					c.Toast("切换分支失败：" + errText)
				}
			})
			return
		}
		if snap != nil {
			s.bufMu.Lock()
			needFallback := !s.disposed.Load() && s.sessionGen == gen && s.activeSessionID == sid && s.reloadedCount == beforeReload
			s.bufMu.Unlock()
			if needFallback {
				s.enqueueEvent(gen, runner.SessionEvent{
					SessionID: sid,
					Kind:      runner.SessionEventReloaded,
					Snapshot:  snap,
				})
			}
		}
		s.postUI(gen, func() {
			s.BranchSwitching.Set(false)
		})
	}()
}

// StartEditFrom enters branch-edit mode for a historical user message row
// without modifying the session tree until the user submits.
func (s *ChatState) StartEditFrom(row *TimelineRow) {
	if s.disposed.Load() || row == nil || row.Kind != timeline.ItemUser {
		return
	}
	if s.IsSessionBusyPeek() {
		return
	}
	eid := row.EntryID.Peek()
	if eid == "" {
		return
	}
	parentID := ""
	for _, n := range s.Tree.Peek().Nodes {
		if n.EntryID == eid {
			parentID = n.ParentID
			break
		}
	}
	target := &BranchEditTarget{
		UserEntryID:   eid,
		ParentEntryID: parentID,
		OriginalText:  row.Text.Peek(),
	}
	s.EditingBranch.Set(target)
	if s.opts.OnStartBranchEdit != nil {
		s.opts.OnStartBranchEdit(target)
	}
}

// CancelEditFrom exits branch-edit mode and restores the user's previous draft
// without touching the session store.
func (s *ChatState) CancelEditFrom() {
	if s.disposed.Load() {
		return
	}
	if s.EditingBranch.Peek() == nil {
		return
	}
	s.EditingBranch.Set(nil)
	if s.opts.OnCancelBranchEdit != nil {
		s.opts.OnCancelBranchEdit(true)
	}
}

// SubmitEditFrom creates a new sibling branch from the active EditingBranch
// target and submits req. On success EditingBranch is cleared; on failure the
// edit target and user text are preserved so the user can retry.
func (s *ChatState) SubmitEditFrom(req runner.SendRequest, onDone func(error)) {
	if s.disposed.Load() || s.runner == nil {
		if onDone != nil {
			onDone(runner.ErrSessionNotOpen)
		}
		return
	}
	target := s.EditingBranch.Peek()
	if target == nil {
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	s.bufMu.Lock()
	if s.sessionGen != s.displayedGen || s.activeSessionID != s.displayedSessionID {
		s.bufMu.Unlock()
		if onDone != nil {
			onDone(runner.ErrSessionNotOpen)
		}
		return
	}
	sid := s.displayedSessionID
	gen := s.displayedGen
	s.bufMu.Unlock()
	if sid == "" {
		if onDone != nil {
			onDone(runner.ErrSessionNotOpen)
		}
		return
	}

	withSummary := s.EditWithSummary.Peek()
	userEntryID := target.UserEntryID
	s.BranchSwitching.Set(true)

	go func() {
		err := s.runner.EditFromEntry(s.baseCtx, sid, userEntryID, req, withSummary)
		s.postUI(gen, func() {
			s.BranchSwitching.Set(false)
			if err == nil {
				s.EditingBranch.Set(nil)
				if s.opts.OnCancelBranchEdit != nil {
					s.opts.OnCancelBranchEdit(false)
				}
			}
			if onDone != nil {
				onDone(err)
			}
		})
	}()
}

// ForkFrom forks the active session starting at row's persisted EntryID into a
// new independent session and invokes OnSessionForked on success.
func (s *ChatState) ForkFrom(row *TimelineRow, customTitle string) {
	if s.disposed.Load() || s.runner == nil || row == nil {
		return
	}
	eid := row.EntryID.Peek()
	if eid == "" {
		return
	}
	s.bufMu.Lock()
	if s.sessionGen != s.displayedGen || s.activeSessionID != s.displayedSessionID {
		s.bufMu.Unlock()
		return
	}
	sid := s.displayedSessionID
	gen := s.displayedGen
	s.bufMu.Unlock()
	if sid == "" {
		return
	}

	opts := session.ForkOptions{
		Cwd:   s.Cwd.Peek(),
		Title: customTitle,
	}
	go func() {
		summary, err := s.runner.ForkSession(s.baseCtx, sid, eid, opts)
		if err != nil {
			errText := err.Error()
			s.postUI(gen, func() {
				if c := s.uiContext(); c != nil {
					c.Toast("分叉会话失败：" + errText)
				}
			})
			return
		}
		s.postUI(gen, func() {
			if c := s.uiContext(); c != nil {
				c.Toast("已分叉为新会话")
			}
			if s.opts.OnSessionForked != nil {
				s.opts.OnSessionForked(summary)
			}
		})
	}()
}

// Export writes the active session to outPath using opts on a background goroutine.
func (s *ChatState) Export(outPath string, opts session.ExportOptions) {
	if s.disposed.Load() || s.runner == nil || outPath == "" {
		return
	}
	s.bufMu.Lock()
	if s.sessionGen != s.displayedGen || s.activeSessionID != s.displayedSessionID {
		s.bufMu.Unlock()
		return
	}
	sid := s.displayedSessionID
	gen := s.displayedGen
	s.bufMu.Unlock()
	if sid == "" {
		return
	}

	go func() {
		err := s.runner.ExportSessionToFile(s.baseCtx, sid, outPath, opts)
		s.postUI(gen, func() {
			c := s.uiContext()
			if c == nil {
				return
			}
			if err != nil {
				c.Toast("导出失败：" + err.Error())
				return
			}
			c.Toast("已导出会话")
		})
	}()
}
