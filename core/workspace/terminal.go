package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// TerminalTarget is captured from the owning session, never from a draft.
// Confirmed refers to directory selection, independent of agent trust.
type TerminalTarget struct {
	SessionID string
	Dir       string
	Confirmed bool
}

func (t TerminalTarget) Directory() (string, error) {
	if t.SessionID == "" || !t.Confirmed || !filepath.IsAbs(t.Dir) {
		return "", errors.New("请先确认会话工作目录")
	}
	dir, err := filepath.EvalSymlinks(t.Dir)
	if err != nil {
		return "", fmt.Errorf("无法定位会话工作目录: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("无法访问会话工作目录: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("会话路径不是目录: %s", dir)
	}
	return dir, nil
}
