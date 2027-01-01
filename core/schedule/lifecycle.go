package schedule

import (
	"context"
	"errors"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

// Pause freezes admission while the native quit dialog is open. Never wait
// for disk I/O on the UI thread. The caller can retry when a write completes.
// Return active session IDs (empty during creation) for deduplicating counts.
func (s *Service) Pause() ([]string, error) {
	if !s.mu.TryLock() {
		return nil, ErrBusy
	}
	defer s.mu.Unlock()
	if len(s.pending) > 0 {
		return nil, ErrStorage
	}
	if len(s.claimed) > 0 {
		return nil, ErrBusy
	}
	s.paused.Store(true)
	ids := make([]string, 0, len(s.active))
	for _, run := range s.active {
		ids = append(ids, run.session)
	}
	return ids, nil
}

func (s *Service) Resume() { s.paused.Store(false) }

// Drain is called off the UI thread after confirmation. Admission stays
// frozen until the host resumes it or shuts down.
func (s *Service) Drain(ctx context.Context) error {
	s.mu.Lock()
	if !s.paused.Load() {
		s.mu.Unlock()
		return ErrBusy
	}
	var done []<-chan struct{}
	for _, run := range s.active {
		run.cancel()
		done = append(done, run.done)
	}
	s.mu.Unlock()
	for _, ch := range done {
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) > 0 {
		return ErrStorage
	}
	return nil
}

// DirectoryUses runs on the removal worker under the exclusive workspace gate.
func (s *Service) DirectoryUses() ([]workspace.Use, error) {
	tasks, err := s.List()
	if err != nil {
		return nil, errors.New("无法核实定时任务目录，请先修复任务存储")
	}
	var out []workspace.Use
	for _, j := range tasks {
		if j.Enabled || j.Running {
			out = append(out, workspace.Use{Path: j.Directory.Path, Reason: "定时任务 " + j.Name})
		}
	}
	return out, nil
}

// OnStartFailure reports attempts rejected before run admission. Session events
// already provide notifications for all runs admitted by the runner.
func (s *Service) OnStartFailure(cb func(string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onStartFailure = cb
}
