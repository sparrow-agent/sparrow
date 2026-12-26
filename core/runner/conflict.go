package runner

import (
	"time"

	"github.com/sparrow-agent/sparrow-agent/session"
)

const externalConflictMessage = "检测到该会话在外部（如 CLI）发生了更新，请重新加载后再继续发送。"

// storeStamp captures the disk state of a session solely via session.Store
// public APIs (never reading JSONL files directly).
type storeStamp struct {
	LeafID         string
	EntryCount     int
	OffBranchCount int
	UpdatedAt      time.Time
}

func readStoreStamp(store session.Store, sessionID, activeLeafID string, explicitRoot ...bool) (storeStamp, error) {
	tr, err := store.Get(sessionID)
	if err != nil {
		return storeStamp{}, err
	}
	root := len(explicitRoot) > 0 && explicitRoot[0]
	return stampFromTranscriptAt(tr, activeLeafID, root), nil
}

func stampFromTranscript(tr *session.Transcript, activeLeafID string) storeStamp {
	return stampFromTranscriptAt(tr, activeLeafID, false)
}

func stampFromTranscriptAt(tr *session.Transcript, activeLeafID string, explicitRoot bool) storeStamp {
	leafID := tr.LeafID
	if leafID == "" && len(tr.Entries) > 0 {
		leafID = tr.Entries[len(tr.Entries)-1].ID
	}
	updatedAt := tr.Header.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = tr.Header.CreatedAt
	}
	for _, e := range tr.Entries {
		if e.Timestamp.After(updatedAt) {
			updatedAt = e.Timestamp
		}
	}

	onBranch := 0
	if !(explicitRoot && activeLeafID == "") {
		targetLeaf := activeLeafID
		if targetLeaf == "" {
			targetLeaf = leafID
		}
		if targetLeaf != "" {
			onBranch = len(session.PathToLeaf(tr.Entries, targetLeaf))
		}
	}
	offBranch := len(tr.Entries) - onBranch
	if offBranch < 0 {
		offBranch = 0
	}

	return storeStamp{
		LeafID:         leafID,
		EntryCount:     len(tr.Entries),
		OffBranchCount: offBranch,
		UpdatedAt:      updatedAt,
	}
}

// conflictsBeforeSend reports whether the persisted session diverged from the
// last synchronized baseline. UpdatedAt-only changes (e.g. UpdateTitle) are ignored.
func conflictsBeforeSend(base, current storeStamp) bool {
	return current.LeafID != base.LeafID || current.EntryCount != base.EntryCount
}

// conflictsAfterRun reports whether an external process wrote to the session
// while our run was executing.
func conflictsAfterRun(preRun storeStamp, sessLeafID string, current storeStamp) bool {
	if sessLeafID != "" && current.LeafID != sessLeafID {
		return true
	}
	if sessLeafID == "" && current.EntryCount > preRun.EntryCount {
		return true
	}
	if current.OffBranchCount > preRun.OffBranchCount {
		return true
	}
	return false
}

// conflictsAfterSwitchBranch reports whether an external process mutated the
// session while SwitchBranch was executing.
func conflictsAfterSwitchBranch(preStamp storeStamp, sessLeafID string, withSummary bool, postStamp storeStamp) bool {
	if withSummary {
		if postStamp.EntryCount > preStamp.EntryCount && postStamp.LeafID != sessLeafID {
			return true
		}
		if postStamp.EntryCount == preStamp.EntryCount && postStamp.LeafID != preStamp.LeafID {
			return true
		}
		return false
	}
	return postStamp.LeafID != preStamp.LeafID || postStamp.EntryCount != preStamp.EntryCount
}
