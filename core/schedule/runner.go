package schedule

import (
	"context"
	"errors"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

var (
	ErrAborted   = errors.New("已中止")
	ErrExecution = errors.New("任务执行失败")
	ErrDirectory = errors.New("任务目录已失效，请重新确认")
)

// Invocation borrows a pinned directory until Executor returns. Executors must
// revalidate Root at both session creation and send admission after any blocking
// preparation. Never substitute another working directory on failure.
type Invocation struct {
	reported func()
	bind     func(string) error
	Task
	Root      *workspace.Root
	StartedAt time.Time
}

// Executor must wait for the actual terminal outcome, including cancellation.
// Only the session ID and safe error categories reach the history file.
type Executor func(context.Context, Invocation) (sessionID string, err error)

type execution struct {
	session   string
	done      chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	automatic bool
	task      Task
	started   time.Time
}

func (s *Service) begin(ctx context.Context, j sdk.Job, start time.Time, automatic bool) (*execution, error) {
	if s.paused.Load() {
		return nil, ErrBusy
	}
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
		s.missed(j.ID, start)
		s.notify()
		return nil, ErrStorage
	}
	ctx, cancel := context.WithCancel(ctx)
	run := &execution{ctx: ctx, cancel: cancel, automatic: automatic, task: s.snapshot(j), started: start, done: make(chan struct{})}
	run.task.Running = true
	s.active[j.ID] = run
	s.notify()
	return run, nil
}

// The SDK has already advanced NextFireAt. Persist a failed attempt on
// recovery instead of replaying a consumed trigger or silently dropping it.
func (s *Service) missed(id string, start time.Time) {
	s.failed = true
	delete(s.claimed, id)
	s.pending[id] = sdk.RunRecord{StartedAt: start, FinishedAt: s.now().UTC(), Status: sdk.RunStatusFailed, Error: "存储失败，未执行"}
}

func (s *Service) invoke(run *execution) (out sdk.RunOutcome) {
	// Session creation alone does not produce a global terminal event.
	// Until the runner accepts a run, the scheduler owns failure reporting.
	reported := false
	defer func() {
		if reported || out.Err == nil || out.Err == ErrAborted {
			return
		}
		s.mu.Lock()
		cb := s.onStartFailure
		s.mu.Unlock()
		if cb != nil {
			cb(run.task.ID)
		}
	}()
	if run.ctx.Err() != nil {
		return sdk.RunOutcome{Err: ErrAborted}
	}
	leave, err := workspace.Admit()
	if err != nil {
		return sdk.RunOutcome{Err: ErrDirectory}
	}
	// Once begin has published active, removal workers can see the
	// reservation through DirectoryUses, including after disabling a job.
	leave()
	root, err := workspace.Open(run.task.Directory.Path)
	if err != nil {
		return sdk.RunOutcome{Err: ErrDirectory}
	}
	defer root.Close()
	dir, err := confirmed(root)
	if err != nil || dir != run.task.Directory {
		return sdk.RunOutcome{Err: ErrDirectory}
	}
	session, err := s.execute(run.ctx, Invocation{reported: func() { reported = true }, Task: run.task, Root: root, StartedAt: run.started, bind: func(id string) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		defer s.notify()
		run.session = id
		// Keep the history link even if this process stops before settlement.
		_, err := s.store.Update(run.task.ID, func(j *sdk.Job) error {
			for i := len(j.History) - 1; i >= 0; i-- {
				h := &j.History[i]
				if h.Status == sdk.RunStatusRunning && h.StartedAt.Equal(run.started) {
					h.SessionID = id
					return nil
				}
			}
			return ErrStorage
		})
		if err != nil {
			return ErrStorage
		}
		return nil
	}})
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, ErrAborted):
		err = ErrAborted
	case errors.Is(err, workspace.ErrRootChanged), errors.Is(err, ErrDirectory):
		err = ErrDirectory
	case err == ErrConfig, err == ErrCreate, err == ErrStorage:
	// Safe categories from SessionExecutor.
	case err != nil:
		err = ErrExecution
	}
	return sdk.RunOutcome{SessionID: session, Err: err}
}

func (s *Service) finish(id string, rec sdk.RunRecord) error {
	defer close(s.active[id].done)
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
func (s *Service) RunNow(ctx context.Context, id string) error { return s.runNow(ctx, id, nil) }

// RunCurrent guards against stale clicks from a second window, including
// attempts which finished between the click and admission.
func (s *Service) RunCurrent(ctx context.Context, t Task) error { return s.runNow(ctx, t.ID, &t) }

func (s *Service) runNow(ctx context.Context, id string, previous *Task) error {
	s.mu.Lock()
	j, err := s.lookup(id)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if previous != nil && (config(j) != previous.Config || j.RunCount != previous.completed) {
		s.mu.Unlock()
		return ErrStale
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

func (s *Service) Abort(id string) error     { return s.abort(id, nil) }
func (s *Service) AbortCurrent(t Task) error { return s.abort(t.ID, &t) }
func (s *Service) abort(id string, previous *Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.active[id]; run != nil {
		if previous != nil && (!previous.Running || previous.completed != run.task.completed) {
			return ErrStale
		}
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
	defer func() { s.mu.Lock(); s.polling = false; clear(s.claimed); s.mu.Unlock() }()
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
	if s.paused.Load() || s.ready() != nil || a.ctx.Err() != nil {
		return nil
	}
	// Only the SDK polling goroutine calls DrainDue. Any previous claims
	// not consumed by launch were skipped by its own overlap guard.
	clear(s.claimed)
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
			s.rollbackID = j.ID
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
		defer delete(s.claimed, id)
		if s.failed && s.claimed[id] {
			s.missed(id, rec.StartedAt)
			return ErrStorage
		}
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
