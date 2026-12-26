package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// SwitchBranch switches an idle session to targetLeafID (empty string switches
// back to the session root), optionally generating a branch summary of the
// abandoned path, and broadcasts SessionEventReloaded with the replayed timeline.
func (m *SessionManager) SwitchBranch(ctx context.Context, sessionID, targetLeafID string, withSummary bool) (*SessionSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ms := m.getSession(sessionID)
	if ms == nil {
		return nil, ErrSessionNotOpen
	}

	preStamp, err := ms.beginIdleWriteOp(false)
	if err != nil {
		return nil, err
	}

	if targetLeafID != "" {
		tr, getErr := m.store.Get(sessionID)
		if getErr != nil {
			ms.abortIdleWriteOp()
			return nil, getErr
		}
		found := false
		for _, e := range tr.Entries {
			if e.ID == targetLeafID {
				found = true
				break
			}
		}
		if !found {
			ms.abortIdleWriteOp()
			return nil, fmt.Errorf("%w: %s", session.ErrEntryNotFound, targetLeafID)
		}
	}

	var opts []agent.SwitchLeafOption
	if withSummary {
		opts = append(opts, agent.WithBranchSummary())
	}
	if opErr := ms.sess.SwitchLeaf(ctx, targetLeafID, opts...); opErr != nil {
		ms.abortIdleWriteOp()
		return nil, opErr
	}

	sessLeaf := ms.sess.LeafID()
	tr, getErr := m.store.Get(sessionID)
	if getErr != nil {
		ms.abortIdleWriteOp()
		return nil, getErr
	}
	res, resErr := m.store.ResolveBranch(sessionID, sessLeaf)
	if resErr != nil {
		ms.abortIdleWriteOp()
		return nil, resErr
	}
	replayed, repErr := timeline.FromTranscript(tr, res)
	if repErr != nil {
		ms.abortIdleWriteOp()
		return nil, repErr
	}
	newModel := ms.sess.Model()
	newProvider := ms.sess.Provider()
	newThinking := ms.sess.ThinkingLevel()
	if win := m.lookupContextWindow(newProvider, newModel); win > 0 {
		timeline.ApplyContextWindow(&replayed.Usage, win)
	}
	postStamp := stampFromTranscript(tr, sessLeaf)
	detectedConflict := false

	ms.mu.Lock()
	ms.opInFlight = false
	ms.state = StateIdle
	ms.model = newModel
	ms.provider = newProvider
	ms.thinkingLevel = newThinking
	ms.leafID = sessLeaf
	ms.stamp = postStamp
	ms.lastActiveAt = m.clock()
	ms.reducer.Reset(replayed)

	var sessEvents []SessionEvent
	if conflictsAfterSwitchBranch(preStamp, sessLeaf, withSummary, postStamp) && !ms.hasConflict {
		ms.hasConflict = true
		detectedConflict = true
		p := ms.reducer.AppendNotice(timeline.NoticeWarning, timeline.NoticeConflict, "检测到外部修改冲突", externalConflictMessage)
		sessEvents = append(sessEvents, SessionEvent{SessionID: sessionID, Kind: SessionEventPatch, Patch: &p})
	}
	snap := ms.snapshotLocked()
	st := snap.Status
	if detectedConflict {
		sessEvents = append(sessEvents, SessionEvent{
			SessionID: sessionID,
			Kind:      SessionEventConflict,
			Message:   externalConflictMessage,
		})
	}
	sessEvents = append(sessEvents,
		SessionEvent{SessionID: sessionID, Kind: SessionEventReloaded, Snapshot: snap},
		SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st},
	)
	shouldDispatch := ms.enqueueLocked(sessEvents, []GlobalEvent{{SessionID: sessionID, Status: &st, ListDirty: detectedConflict}})
	ms.mu.Unlock()

	if shouldDispatch {
		ms.flushEvents()
	}
	return snap, nil
}

// EditFromEntry creates a sibling branch at userEntryID's parent entry
// (including "" for the first message in a session) and immediately sends req.
func (m *SessionManager) EditFromEntry(ctx context.Context, sessionID, userEntryID string, req SendRequest, withSummary bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 {
		return fmt.Errorf("runner: message text or images must not be empty")
	}
	if strings.TrimSpace(userEntryID) == "" {
		return fmt.Errorf("runner: userEntryID must not be empty")
	}
	if m.getSession(sessionID) == nil {
		return ErrSessionNotOpen
	}

	tr, err := m.store.Get(sessionID)
	if err != nil {
		return err
	}
	var target *session.Entry
	for i := range tr.Entries {
		if tr.Entries[i].ID == userEntryID {
			target = &tr.Entries[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("%w: %s", session.ErrEntryNotFound, userEntryID)
	}
	if target.Type != session.EntryTypeMessage || target.Message == nil || target.Message.Role != session.RoleUser {
		return fmt.Errorf("runner: entry %s is not a user message", userEntryID)
	}

	if _, err := m.SwitchBranch(ctx, sessionID, target.ParentID, withSummary); err != nil {
		return err
	}
	return m.Send(ctx, sessionID, req)
}

// ForkSession forks sessionID at fromEntryID into a new independent session.
// When opts.Cwd is empty, the source session's Cwd is inherited.
func (m *SessionManager) ForkSession(ctx context.Context, sessionID, fromEntryID string, opts session.ForkOptions) (*session.Summary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(fromEntryID) == "" {
		return nil, fmt.Errorf("runner: fromEntryID must not be empty")
	}
	if m.isClosed() {
		return nil, agent.ErrSessionClosed
	}

	if ms := m.getSession(sessionID); ms != nil {
		ms.mu.Lock()
		busy := ms.runInFlight || ms.opInFlight || ms.state != StateIdle
		ms.mu.Unlock()
		if busy {
			return nil, agent.ErrSessionBusy
		}
	}

	tr, err := m.store.Get(sessionID)
	if err != nil {
		return nil, err
	}
	found := false
	for _, e := range tr.Entries {
		if e.ID == fromEntryID {
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: %s", session.ErrEntryNotFound, fromEntryID)
	}
	if strings.TrimSpace(opts.Cwd) == "" {
		opts.Cwd = tr.Header.Cwd
	}

	summary, err := m.store.Fork(sessionID, fromEntryID, opts)
	if err != nil {
		return nil, err
	}
	m.emitGlobal(GlobalEvent{SessionID: summary.ID, ListDirty: true})
	return summary, nil
}

// ExportSession streams sessionID exported via session.Store.Export to w.
func (m *SessionManager) ExportSession(ctx context.Context, sessionID string, w io.Writer, opts session.ExportOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if w == nil {
		return fmt.Errorf("runner: export writer must not be nil")
	}
	return m.store.Export(sessionID, w, opts)
}

// ExportSessionToFile atomically writes an exported session to outPath using a
// temp file in the destination directory and rename.
func (m *SessionManager) ExportSessionToFile(ctx context.Context, sessionID, outPath string, opts session.ExportOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cleaned := filepath.Clean(strings.TrimSpace(outPath))
	if cleaned == "" || cleaned == "." {
		return fmt.Errorf("runner: export path must not be empty")
	}
	if opts.Format == "" {
		opts.Format = session.ExportFormatFromPath(cleaned)
	}
	dir := filepath.Dir(cleaned)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".sparrow-export-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err := m.store.Export(sessionID, tmp, opts); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, cleaned); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// SessionTree returns the navigable tree topology for sessionID.
func (m *SessionManager) SessionTree(ctx context.Context, sessionID string) (timeline.TreeSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return timeline.TreeSnapshot{}, err
	}
	tr, err := m.store.Get(sessionID)
	if err != nil {
		return timeline.TreeSnapshot{}, err
	}
	activeLeaf := tr.LeafID
	if ms := m.getSession(sessionID); ms != nil {
		ms.mu.Lock()
		if ms.leafID != "" {
			activeLeaf = ms.leafID
		}
		ms.mu.Unlock()
	}
	return timeline.BuildTree(tr, activeLeaf), nil
}

func (ms *managedSession) abortIdleWriteOp() {
	ms.mu.Lock()
	ms.opInFlight = false
	if ms.state == StateCompacting {
		ms.state = StateIdle
	}
	ms.mu.Unlock()
}
