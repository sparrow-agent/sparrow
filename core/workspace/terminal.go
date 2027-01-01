package workspace

import "errors"

// TerminalTarget is captured from the owning session, never from a draft.
// Confirmed refers to directory selection, independent of agent trust.
type TerminalTarget struct {
	SessionID string
	Dir       string
	Confirmed bool
}

// Open pins the initial directory across library loading and deferred PTY start.
func (t TerminalTarget) Open() (*Root, error) {
	if t.SessionID == "" || !t.Confirmed {
		return nil, errors.New("请先确认会话工作目录")
	}
	return Open(t.Dir)
}
