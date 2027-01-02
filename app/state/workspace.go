package state

import "github.com/sparrow-agent/sparrow/core/runner"

// OwnsSession covers the handoff between a worker committing the new
// subscription and its snapshot reaching the UI.
func (s *ChatState) OwnsSession(id string) bool {
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	return !s.disposed.Load() && id != "" && (id == s.opening || id == s.activeSessionID || id == s.displayedSessionID)
}

func (s *ChatState) cancelOpening(id string) {
	s.bufMu.Lock()
	if s.opening == id && id != "" {
		s.openGen++
		s.opening = ""
	}
	s.bufMu.Unlock()
}

// HasUnsent includes inactive drafts and the draft stashed during branch edits.
// The live draft supersedes the cached copy for the displayed session.
func (s *ComposerState) HasUnsent() bool {
	for _, blocks := range s.terminalBySession {
		if len(blocks) > 0 {
			return true
		}
	}
	if len(s.TerminalBlocks.Peek()) > 0 || len(s.stashedTerminal) > 0 || s.Draft.Peek() != "" || len(s.Attachments.Peek()) > 0 || s.stashedDraft != "" || len(s.stashedAttachments) > 0 {
		return true
	}
	for id, d := range s.draftsBySession {
		if id != s.currentSessionID && d != "" {
			return true
		}
	}
	for id, a := range s.attachmentsBySession {
		if id != s.currentSessionID && len(a) > 0 {
			return true
		}
	}
	for _, n := range s.reservedSlotsBySession {
		if n > 0 {
			return true
		}
	}
	return false
}

// SetWindowProject requires confirmation before the first submission.
func (s *ComposerState) SetWindowProject(cwd string) {
	s.SetDraftCwd(cwd)
	s.confirmProject = true
}

// CountPending uses the same fallback as the approval list for older snapshots.
func CountPending(statuses map[string]runner.SessionStatus) int {
	total := 0
	for _, st := range statuses {
		n := st.PendingApprovals
		if st.State == runner.StateAwaitingApproval && n < 1 {
			n = 1
		}
		total += n
	}
	return total
}

// BlocksReminder is called on the UI thread for the displayed session only.
func (s *ComposerState) BlocksReminder() bool {
	_, composing := s.InputState()
	return composing || s.Draft.Peek() != "" || len(s.Attachments.Peek()) != 0 || s.reservedSlotsBySession[s.currentSessionID] > 0 ||
		len(s.TerminalBlocks.Peek()) != 0 || s.CommandDialog.Peek() != nil || s.PendingDraftDirConfirm.Peek() != nil ||
		s.Submitting.Peek() || s.ConfigPending.Peek() || s.ReminderOverlayOpen != nil && s.ReminderOverlayOpen()
}
