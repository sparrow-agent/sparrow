package state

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
	if s.Draft.Peek() != "" || len(s.Attachments.Peek()) > 0 || s.stashedDraft != "" || len(s.stashedAttachments) > 0 {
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
