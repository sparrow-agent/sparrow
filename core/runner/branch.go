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
	"github.com/sparrow-agent/sparrow/core/workspace"
)

// SwitchBranch switches an idle session to targetLeafID (empty string switches
// back to the empty session root), optionally generating a branch summary of
// the abandoned path, and broadcasts SessionEventReloaded with the replayed timeline.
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

	if refreshErr := ms.refreshHandleIfStale(ctx); refreshErr != nil {
		ms.abortIdleWriteOp()
		return nil, refreshErr
	}

	var opts []agent.SwitchLeafOption
	if withSummary {
		opts = append(opts, agent.WithBranchSummary())
	}
	sess := ms.handle()
	if opErr := sess.SwitchLeaf(ctx, targetLeafID, opts...); opErr != nil {
		ms.abortIdleWriteOp()
		return nil, opErr
	}

	sessLeaf := sess.LeafID()
	explicitRoot := targetLeafID == "" && sessLeaf == ""
	replayed, postStamp, err := m.replayAtLeaf(sessionID, sessLeaf, explicitRoot, ms.cwd, sess.Provider(), sess.Model())
	if err != nil {
		ms.abortIdleWriteOp()
		return nil, err
	}
	newModel := sess.Model()
	newProvider := sess.Provider()
	newThinking := sess.ThinkingLevel()
	newAlias := ""
	if bProv, bAlias, bModel, idErr := m.resolveBranchModelIdentity(sessionID, sessLeaf, explicitRoot); idErr == nil {
		if bProv != "" {
			newProvider = bProv
		}
		if bModel != "" {
			newModel = bModel
		}
		newAlias = bAlias
	}
	detectedConflict := false

	needCredRefresh := false
	if m.creds != nil {
		appCfg, _, cat := m.loadConfigAndCatalog()
		newCredRef := m.lookupCredentialRef(appCfg, cat, newProvider, newAlias, newModel)
		ms.mu.Lock()
		prevCredRef := ms.activeCredRef
		ms.mu.Unlock()
		if newCredRef != prevCredRef || newCredRef != "" {
			needCredRefresh = true
		}
	}

	ms.mu.Lock()
	ms.opInFlight = false
	ms.state = StateIdle
	ms.model = newModel
	ms.modelAlias = newAlias
	ms.provider = newProvider
	ms.thinkingLevel = newThinking
	if needCredRefresh {
		ms.forceRefresh = true
	}
	ms.leafID = sessLeaf
	ms.explicitRoot = explicitRoot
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
	ms.armReminderLocked(0)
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

// EditFromEntry atomically reserves the session, validates req against the
// target parent branch, switches to userEntryID's parent entry (including ""
// for the first message in a session), and transitions directly into running
// req without exposing an intermediate idle window where another operation
// could hijack the branch.
func (m *SessionManager) EditFromEntry(ctx context.Context, sessionID, userEntryID string, req SendRequest, withSummary bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 && len(req.Terminal) == 0 {
		return fmt.Errorf("runner: message text or images must not be empty")
	}
	if strings.TrimSpace(userEntryID) == "" {
		return fmt.Errorf("runner: userEntryID must not be empty")
	}
	ms := m.getSession(sessionID)
	if ms == nil {
		return ErrSessionNotOpen
	}

	preStamp, err := ms.beginIdleWriteOp(false)
	if err != nil {
		return err
	}

	tr, err := m.store.Get(sessionID)
	if err != nil {
		ms.abortIdleWriteOp()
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
		ms.abortIdleWriteOp()
		return fmt.Errorf("%w: %s", session.ErrEntryNotFound, userEntryID)
	}
	if target.Type != session.EntryTypeMessage || target.Message == nil || target.Message.Role != session.RoleUser {
		ms.abortIdleWriteOp()
		return fmt.Errorf("runner: entry %s is not a user message", userEntryID)
	}

	targetParent := target.ParentID
	targetProvider := tr.Header.Provider
	targetAlias := tr.Header.ModelAlias
	targetModel := tr.Header.Model
	if targetParent != "" {
		if res, resErr := m.store.ResolveBranch(sessionID, targetParent); resErr == nil {
			if res.ActiveProvider != "" {
				targetProvider = res.ActiveProvider
			}
			if res.ActiveModel != "" {
				targetModel = res.ActiveModel
				targetAlias = res.ActiveModelAlias
			}
		}
	}

	// Prepare and validate payload AND target credential BEFORE mutating the active branch.
	terminal, hint := timeline.UserParts(target.Message)
	previous := SendRequest{Text: target.Message.Text(), TerminalParts: terminal, ReferenceHint: hint}
	parts, imgRefs, err := m.prepareContentParts(ctx, ms.cwd, targetProvider, targetModel, &req, previous)
	if err != nil {
		ms.abortIdleWriteOp()
		return err
	}
	if m.creds != nil {
		appCfg, _, cat := m.loadConfigAndCatalog()
		if _, _, credErr := m.resolveNamedCredential(ctx, appCfg, cat, targetProvider, targetAlias, targetModel); credErr != nil {
			ms.abortIdleWriteOp()
			return credErr
		}
	}

	if refreshErr := ms.refreshHandleIfStale(ctx); refreshErr != nil {
		ms.abortIdleWriteOp()
		return refreshErr
	}

	var opts []agent.SwitchLeafOption
	if withSummary {
		opts = append(opts, agent.WithBranchSummary())
	}
	sess := ms.handle()
	if opErr := sess.SwitchLeaf(ctx, targetParent, opts...); opErr != nil {
		ms.abortIdleWriteOp()
		return opErr
	}

	sessLeaf := sess.LeafID()
	explicitRoot := targetParent == "" && sessLeaf == ""
	newModel := sess.Model()
	newProvider := sess.Provider()
	newThinking := sess.ThinkingLevel()
	newAlias := targetAlias
	if bProv, bAlias, bModel, idErr := m.resolveBranchModelIdentity(sessionID, sessLeaf, explicitRoot); idErr == nil {
		if bProv != "" {
			newProvider = bProv
		}
		if bModel != "" {
			newModel = bModel
		}
		newAlias = bAlias
	}

	if m.creds != nil {
		appCfg, _, cat := m.loadConfigAndCatalog()
		newCredRef := m.lookupCredentialRef(appCfg, cat, newProvider, newAlias, newModel)
		ms.mu.Lock()
		prevCredRef := ms.activeCredRef
		ms.mu.Unlock()
		if newCredRef != prevCredRef || newCredRef != "" {
			if rbErr := ms.rebuildHandleForIdentity(ctx, m.currentConfigRev(), sessLeaf, explicitRoot, newProvider, newAlias, newModel, false); rbErr != nil {
				// Keep cached branch/model identity and stamp aligned with persisted
				// state so a retry never injects the old branch's credential or trips
				// a false external conflict.
				postStamp, stampErr := readStoreStamp(m.store, sessionID, sessLeaf, explicitRoot && sessLeaf == "")
				ms.mu.Lock()
				ms.leafID = sessLeaf
				ms.explicitRoot = explicitRoot
				if stampErr == nil {
					ms.stamp = postStamp
				}
				ms.model = newModel
				ms.modelAlias = newAlias
				ms.provider = newProvider
				ms.thinkingLevel = newThinking
				ms.forceRefresh = true
				ms.mu.Unlock()
				ms.abortIdleWriteOp()
				return rbErr
			}
			sess = ms.handle()
			newModel = sess.Model()
			newProvider = sess.Provider()
			newThinking = sess.ThinkingLevel()
		}
	}

	replayed, postStamp, err := m.replayAtLeaf(sessionID, sessLeaf, explicitRoot, ms.cwd, newProvider, newModel)
	if err != nil {
		ms.abortIdleWriteOp()
		return err
	}

	runCtx, runCancel := context.WithCancel(m.baseCtx)
	runDone := make(chan struct{})

	// Acquire m.mu before ms.mu so bgWG.Add is strictly serialized with Close.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		ms.abortIdleWriteOp()
		runCancel()
		close(runDone)
		return agent.ErrSessionClosed
	}
	ms.mu.Lock()
	if ms.closed {
		ms.opInFlight = false
		ms.mu.Unlock()
		m.mu.Unlock()
		runCancel()
		close(runDone)
		return agent.ErrSessionClosed
	}

	ms.opInFlight = false
	ms.model = newModel
	ms.modelAlias = newAlias
	ms.provider = newProvider
	ms.thinkingLevel = newThinking
	ms.leafID = sessLeaf
	ms.explicitRoot = explicitRoot
	ms.stamp = postStamp
	ms.reducer.Reset(replayed)

	var sessEvents []SessionEvent
	detectedConflict := false
	if conflictsAfterSwitchBranch(preStamp, sessLeaf, withSummary, postStamp) && !ms.hasConflict {
		ms.hasConflict = true
		detectedConflict = true
		p := ms.reducer.AppendNotice(timeline.NoticeWarning, timeline.NoticeConflict, "检测到外部修改冲突", externalConflictMessage)
		sessEvents = append(sessEvents, SessionEvent{SessionID: sessionID, Kind: SessionEventPatch, Patch: &p})
	}
	if detectedConflict {
		// Conflict detected after switching; return conflict without launching run.
		ms.state = StateIdle
		snap := ms.snapshotLocked()
		st := snap.Status
		sessEvents = append(sessEvents,
			SessionEvent{SessionID: sessionID, Kind: SessionEventConflict, Message: externalConflictMessage},
			SessionEvent{SessionID: sessionID, Kind: SessionEventReloaded, Snapshot: snap},
			SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st},
		)
		shouldDispatch := ms.enqueueLocked(sessEvents, []GlobalEvent{{SessionID: sessionID, Status: &st, ListDirty: true}})
		ms.mu.Unlock()
		m.mu.Unlock()
		runCancel()
		close(runDone)
		if shouldDispatch {
			ms.flushEvents()
		}
		return ErrExternalConflict
	}

	// Atomically transition from op reservation into active run.
	ms.runInFlight = true
	ms.state = StateRunning
	ms.lastActiveAt = m.clock()
	ms.lastError = ""
	ms.preRunStamp = postStamp
	ms.beginResultLocked()
	ms.runCancel = runCancel
	ms.runDone = runDone

	reloadedSnap := ms.snapshotLocked()
	userPatch := ms.reducer.AppendUser(timeline.UserItem{Text: req.Text, Images: imgRefs, TerminalParts: req.TerminalParts, ReferenceHint: req.ReferenceHint})
	ms.hasSentMsg = true
	st := ms.statusLocked()
	sessEvents = append(sessEvents,
		SessionEvent{SessionID: sessionID, Kind: SessionEventReloaded, Snapshot: reloadedSnap},
		SessionEvent{SessionID: sessionID, Kind: SessionEventPatch, Patch: &userPatch},
		SessionEvent{SessionID: sessionID, Kind: SessionEventStatus, Status: &st},
	)
	shouldDispatch := ms.enqueueLocked(sessEvents, []GlobalEvent{{SessionID: sessionID, Status: &st}})
	m.bgWG.Add(1)
	ms.mu.Unlock()
	m.mu.Unlock()

	// Start the run goroutine BEFORE flushing callbacks so subscribers cannot deadlock Close().
	go func() {
		defer m.bgWG.Done()
		defer close(runDone)
		defer runCancel()

		if err := runCtx.Err(); err != nil {
			ms.finishRun(err)
			return
		}
		_, runErr := sess.StreamContent(runCtx, parts, nil)
		ms.finishRun(runErr)
	}()

	if shouldDispatch {
		ms.flushEvents()
	}
	return nil
}

func (m *SessionManager) replayAtLeaf(sessionID, sessLeaf string, explicitRoot bool, cwd, provider, model string) (timeline.Snapshot, storeStamp, error) {
	tr, getErr := m.store.Get(sessionID)
	if getErr != nil {
		return timeline.Snapshot{}, storeStamp{}, getErr
	}
	var res *session.BranchResolution
	if !(explicitRoot && sessLeaf == "") {
		var resErr error
		res, resErr = m.store.ResolveBranch(sessionID, sessLeaf)
		if resErr != nil {
			return timeline.Snapshot{}, storeStamp{}, resErr
		}
	}
	replayed, repErr := timeline.FromTranscriptAtLeaf(tr, res, sessLeaf, explicitRoot)
	if repErr != nil {
		return timeline.Snapshot{}, storeStamp{}, repErr
	}
	if win := m.lookupContextWindow(provider, model); win > 0 {
		timeline.ApplyContextWindow(&replayed.Usage, win)
	}
	m.restoreProofs(sessionID, cwd, replayed)
	postStamp := stampFromTranscriptAt(tr, sessLeaf, explicitRoot)
	return replayed, postStamp, nil
}

// ForkSession forks sessionID at fromEntryID into a new independent session.
// When opts.Cwd is empty, the source session's Cwd is inherited.
func (m *SessionManager) ForkSession(ctx context.Context, sessionID, fromEntryID string, opts session.ForkOptions) (*session.Summary, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return nil, gateErr
	}
	defer leave()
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
	useLatest := true
	if ms := m.getSession(sessionID); ms != nil {
		ms.mu.Lock()
		if ms.explicitRoot && ms.leafID == "" {
			activeLeaf = ""
			useLatest = false
		} else if ms.leafID != "" {
			activeLeaf = ms.leafID
		}
		ms.mu.Unlock()
	}
	return timeline.BuildTreeAtLeaf(tr, activeLeaf, useLatest), nil
}

func (ms *managedSession) abortIdleWriteOp() {
	ms.mu.Lock()
	ms.opInFlight = false
	if ms.state == StateCompacting {
		ms.state = StateIdle
	}
	ms.armReminderLocked(0)
	ms.mu.Unlock()
}
