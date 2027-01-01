package schedule

import (
	"context"
	"errors"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
)

var (
	ErrAborted   = errors.New("已中止")
	ErrExecution = errors.New("任务执行失败")
	ErrDirectory = errors.New("任务目录已失效，请重新确认")
)

// Executor must wait for the actual terminal outcome, including cancellation.
// Only the session ID and safe error categories reach the history file.
type Executor func(context.Context, Task) (sessionID string, err error)

type execution struct {
	ctx       context.Context
	cancel    context.CancelFunc
	automatic bool
	task      Task
}

func (s *Service) begin(ctx context.Context, j sdk.Job, start time.Time, automatic bool) (*execution, error) {
	if s.execute == nil {
		return nil, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.active[j.ID] != nil {
		return nil, ErrBusy
	}
	delete(s.claimed, j.ID)
	if err := s.store.RecordRun(j.ID, sdk.RunRecord{StartedAt: start, Status: sdk.RunStatusRunning}); err != nil {
		s.failed = true
		s.notify()
		return nil, ErrStorage
	}
	ctx, cancel := context.WithCancel(ctx)
	run := &execution{ctx, cancel, automatic, s.snapshot(j)}
	run.task.Running = true
	s.active[j.ID] = run
	s.notify()
	return run, nil
}

func (s *Service) invoke(run *execution) sdk.RunOutcome {
	if run.ctx.Err() != nil {
		return sdk.RunOutcome{Err: ErrAborted}
	}
	if run.task.Directory.Validate() != nil {
		return sdk.RunOutcome{Err: ErrDirectory}
	}
	session, err := s.execute(run.ctx, run.task)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, ErrAborted):
		err = ErrAborted
	case err != nil:
		err = ErrExecution
	}
	return sdk.RunOutcome{SessionID: session, Err: err}
}

func (s *Service) finish(id string, rec sdk.RunRecord) error {
	s.active[id].cancel()
	delete(s.active, id)
	defer s.notify()
	if s.store.RecordRun(id, rec) != nil {
		s.pending[id] = rec
		s.failed = true
		return ErrStorage
	}
	return nil
}

// RunNow blocks through completion. It also works for disabled jobs and never
// advances the automatic schedule.
func (s *Service) RunNow(ctx context.Context, id string) error {
	s.mu.Lock()
	j, err := s.lookup(id)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	start := s.now().UTC()
	run, err := s.begin(ctx, j, start, false)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	out := s.invoke(run)
	rec := sdk.RunRecord{StartedAt: start, FinishedAt: s.now().UTC(), Status: sdk.RunStatusSucceeded, SessionID: out.SessionID}
	if out.Err != nil {
		rec.Status = sdk.RunStatusFailed
		rec.Error = out.Err.Error()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.finish(id, rec); err != nil {
		return err
	}
	return out.Err
}

func (s *Service) Abort(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.active[id]; run != nil {
		run.cancel()
		return nil
	}
	return ErrIdle
}

// Run polls immediately and every 15 seconds. Cancellation waits for automatic
// executions to return and their terminal records to be written.
func (s *Service) Run(ctx context.Context) error {
	s.mu.Lock()
	if err := s.ready(); err != nil {
		s.mu.Unlock()
		return err
	}
	if s.execute == nil {
		s.mu.Unlock()
		return ErrUnavailable
	}
	if s.polling {
		s.mu.Unlock()
		return ErrBusy
	}
	s.polling = true
	adapter := &runnerStore{s.store, s, ctx}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.polling = false; s.mu.Unlock() }()
	runner, err := sdk.NewRunner(sdk.RunnerOptions{Store: adapter, Dispatch: adapter.dispatch, Now: s.now,
		TickInterval: sdk.DefaultTickInterval, OverlapPolicy: sdk.OverlapSkip, MisfirePolicy: sdk.MisfireSkip})
	if err != nil {
		return err
	}
	if err = runner.Run(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready()
}

// runnerStore interposes on the two Store methods used by SDK Runner v0.4.0.
// A claim is invalidated by edits or manual starts before RecordRun. Only
// accepted automatic starts may dispatch or write a terminal record.
type runnerStore struct {
	*sdk.FileStore
	s   *Service
	ctx context.Context
}

func (a *runnerStore) DrainDue(now time.Time, skip bool) []sdk.Job {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready() != nil || a.ctx.Err() != nil {
		return nil
	}
	due := false
	for _, j := range s.store.List() {
		if j.Enabled && !j.NextFireAt.After(now) {
			due = true
			break
		}
	}
	if !due {
		return nil
	}
	jobs := s.store.DrainDue(now, skip)
	defer s.notify()
	// FileStore silently rolls back and returns nil on a failed claim write.
	// A skipped misfire, unlike a rollback, always advances NextFireAt.
	for _, j := range s.store.List() {
		if j.Enabled && !j.NextFireAt.After(now) {
			s.failed = true
			return nil
		}
	}
	s.claimed = make(map[string]bool, len(jobs))
	accepted := jobs[:0]
	for _, j := range jobs {
		if s.active[j.ID] == nil {
			s.claimed[j.ID] = true
			accepted = append(accepted, j)
		}
	}
	return accepted
}

func (a *runnerStore) RecordRun(id string, rec sdk.RunRecord) error {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Status == sdk.RunStatusRunning {
		j, err := s.lookup(id)
		if err != nil {
			return err
		}
		if !s.claimed[id] || !j.Enabled {
			return ErrBusy
		}
		_, err = s.begin(a.ctx, j, rec.StartedAt, true)
		return err
	}
	if run := s.active[id]; run != nil && run.automatic {
		return s.finish(id, rec)
	}
	return nil
}

func (a *runnerStore) dispatch(_ context.Context, j sdk.Job) sdk.RunOutcome {
	// SDK still calls Dispatch after RecordRun fails.
	a.s.mu.Lock()
	run := a.s.active[j.ID]
	a.s.mu.Unlock()
	if run == nil || !run.automatic {
		return sdk.RunOutcome{Err: ErrUnavailable}
	}
	return a.s.invoke(run)
}
