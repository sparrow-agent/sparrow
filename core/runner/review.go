package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/sparrow-agent/sparrow/core/timeline"
)

// The SDK header is session-wide. Persist only fingerprints of calls actually
// observed in this desktop run, never arguments, paths or tool output.
func digest(parts ...string) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func fingerprint(id, cwd string, it timeline.Item) string {
	tc := it.ToolCall
	return digest(id, cwd, it.EntryID, tc.ResultEntry, tc.ToolCallID, tc.ToolName, tc.ArgumentPath())
}
func (m *SessionManager) reviewFile(id string) string {
	return filepath.Join(m.reviewDir, digest(id)+".json")
}
func (m *SessionManager) readProofs(id string) map[string]bool {
	proofs := map[string]bool{}
	if m.reviewDir != "" {
		p := m.reviewFile(id)
		if info, e := os.Lstat(p); e == nil && info.Mode().IsRegular() && info.Size() <= 8<<20 {
			if b, e := os.ReadFile(p); e == nil && json.Unmarshal(b, &proofs) == nil && proofs != nil {
				return proofs
			}
		}
	}
	return map[string]bool{}
}
func (m *SessionManager) restoreProofs(id, cwd string, s timeline.Snapshot) {
	proofs := m.readProofs(id)
	for _, it := range s.Items {
		if tc := it.ToolCall; tc != nil && tc.History && tc.ResultMatched && proofs[fingerprint(id, cwd, it)] {
			tc.SourceDir = cwd
		}
	}
}
func (ms *managedSession) saveProofs(start int, live map[string]string, s timeline.Snapshot) {
	m := ms.mgr
	if m.reviewDir == "" || len(live) == 0 {
		return
	}
	tr, e := m.store.Get(ms.id)
	if e != nil || start < 0 || start >= len(tr.Entries) {
		return
	}
	fresh := map[string]bool{}
	for _, entry := range tr.Entries[start:] {
		fresh[entry.ID] = true
	}
	proofs := m.readProofs(ms.id)
	changed := false
	for _, it := range s.Items {
		tc := it.ToolCall
		if tc == nil || !tc.ResultMatched || !fresh[it.EntryID] || !fresh[tc.ResultEntry] || tc.ArgumentPath() == "" || live[tc.ToolCallID] != digest(tc.ToolName, tc.ArgumentPath()) {
			continue
		}
		proofs[fingerprint(ms.id, ms.cwd, it)] = true
		changed = true
	}
	if !changed || os.MkdirAll(m.reviewDir, 0700) != nil {
		return
	}
	tmp, e := os.CreateTemp(m.reviewDir, ".review-*")
	if e != nil {
		return
	}
	defer os.Remove(tmp.Name())
	e = json.NewEncoder(tmp).Encode(proofs)
	if tmp.Close() == nil && e == nil {
		_ = os.Rename(tmp.Name(), m.reviewFile(ms.id))
	}
}
