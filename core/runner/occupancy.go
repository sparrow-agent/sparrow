package runner

import "github.com/sparrow-agent/sparrow/core/workspace"

// DirectoryUses includes idle handles, pending writes and sessions whose
// window has closed. Snapshot under manager -> session locks, no disk I/O.
func (m *SessionManager) DirectoryUses() ([]workspace.Use, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || len(m.deleting) > 0 {
		return nil, workspace.ErrRemoving
	}
	var out []workspace.Use
	for id, ms := range m.sessions {
		ms.mu.Lock()
		out = append(out, workspace.Use{Path: ms.cwd, Reason: "会话 " + id + "（含后台任务或尚未释放的空闲会话）"})
		ms.mu.Unlock()
	}
	return out, nil
}
