package schedule

import (
	"context"
	"os"
	"testing"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
)

func TestGrace(t *testing.T) {
	for _, late := range []time.Duration{0, time.Minute - time.Nanosecond, time.Minute, 48 * time.Hour} {
		t.Run(late.String(), func(t *testing.T) {
			s, c, now := setup(t, nil)
			j, err := s.Create(c)
			check(t, err)
			*now = j.NextFireAt.Add(late)
			a := runnerStore{s.store, s, t.Context()}
			due := a.DrainDue(*now, true)
			if (len(due) == 1) != (late < time.Minute) {
				t.Fatal(due)
			}
			got, err := s.Get(j.ID)
			check(t, err)
			if !got.NextFireAt.Equal(now.Add(time.Hour)) || len(a.DrainDue(*now, true)) != 0 {
				t.Fatal(got)
			}
		})
	}
}

func TestRunnerAbort(t *testing.T) {
	started := make(chan struct{})
	s, c, now := setup(t, func(ctx context.Context, j Invocation) (string, error) {
		close(started)
		<-ctx.Done()
		return "session", ctx.Err()
	})
	j, err := s.Create(c)
	check(t, err)
	*now = j.NextFireAt
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no dispatch")
	}
	if s.RunNow(ctx, j.ID) != ErrBusy || s.Delete(j.ID) != ErrBusy || s.Close() != ErrBusy {
		t.Fatal("missing exclusion")
	}
	if _, err = s.Update(j.ID, c); err != ErrBusy {
		t.Fatal(err)
	}
	check(t, s.SetEnabled(j.ID, false))
	got, err := s.Get(j.ID)
	check(t, err)
	if got.Enabled || !got.Running || len(got.History) != 1 {
		t.Fatal(got)
	}
	events, stop := s.Subscribe()
	defer stop()
	<-events
	check(t, s.Abort(j.ID))
	select {
	case <-events:
	case <-time.After(3 * time.Second):
		t.Fatal("abort timeout")
	}
	cancel()
	check(t, <-done)
	got, err = s.Get(j.ID)
	check(t, err)
	if got.Running || len(got.History) != 1 || got.History[0].Error != ErrAborted.Error() || got.History[0].SessionID != "session" {
		t.Fatal(got)
	}
}

func TestReplacedDirectory(t *testing.T) {
	s, c, _ := setup(t, func(context.Context, Invocation) (string, error) { t.Fatal("ran in replacement"); return "", nil })
	j, err := s.Create(c)
	check(t, err)
	check(t, os.Rename(c.Directory.Path, c.Directory.Path+".old"))
	check(t, os.Mkdir(c.Directory.Path, 0700))
	check(t, s.SetEnabled(j.ID, false))
	if s.SetEnabled(j.ID, true) == nil || s.RunNow(t.Context(), j.ID) != ErrDirectory {
		t.Fatal("accepted replacement")
	}
}

// Force rename failures even when running as root.
func blockWrites(t *testing.T, s *Service) func() {
	t.Helper()
	check(t, os.Rename(s.path, s.path+".saved"))
	check(t, os.Mkdir(s.path, 0700))
	return func() {
		check(t, os.Remove(s.path))
		check(t, os.Rename(s.path+".saved", s.path))
	}
}

func TestWriteFailure(t *testing.T) {
	var restore func()
	calls := 0
	s, c, now := setup(t, func(context.Context, Invocation) (string, error) {
		calls++
		return "done", nil
	})
	j, err := s.Create(c)
	check(t, err)
	*now = j.NextFireAt
	a := runnerStore{s.store, s, t.Context()}
	restore = blockWrites(t, s)
	if s.Delete(j.ID) != ErrStorage {
		t.Fatal("delete succeeded")
	}
	if len(a.DrainDue(*now, true)) != 0 {
		t.Fatal("dispatched on rollback")
	}
	if s.Retry() != ErrStorage {
		t.Fatal("false recovery after claim rollback")
	}
	if _, err = s.List(); err != ErrStorage {
		t.Fatal(err)
	}
	restore()
	check(t, s.Retry())
	due := a.DrainDue(*now, true)
	if len(due) != 1 {
		t.Fatal(due)
	}
	restore = blockWrites(t, s)
	rec := sdk.RunRecord{StartedAt: *now, Status: sdk.RunStatusRunning}
	if a.RecordRun(j.ID, rec) != ErrStorage {
		t.Fatal("start written")
	}
	a.dispatch(t.Context(), due[0])
	rec.Status = sdk.RunStatusFailed
	check(t, a.RecordRun(j.ID, rec))
	if s.Retry() != ErrStorage {
		t.Fatal("false recovery after start failure")
	}
	if calls != 0 {
		t.Fatal("executed without start record")
	}
	restore()
	check(t, s.Retry())
	original := s.execute
	s.execute = func(ctx context.Context, j Invocation) (string, error) {
		restore = blockWrites(t, s)
		return original(ctx, j)
	}
	if s.RunNow(t.Context(), j.ID) != ErrStorage || s.RunNow(t.Context(), j.ID) != ErrStorage || s.Retry() != ErrStorage {
		t.Fatal("not paused")
	}
	restore()
	check(t, s.Retry())
	got, err := s.Get(j.ID)
	check(t, err)
	if calls != 1 || len(got.History) != 2 || got.History[0].Error != "存储失败，未执行" || got.History[1].SessionID != "done" {
		t.Fatal(calls, got)
	}
}

func TestClaimInvalidation(t *testing.T) {
	calls := 0
	s, c, now := setup(t, func(context.Context, Invocation) (string, error) { calls++; return "s", nil })
	j, err := s.Create(c)
	check(t, err)
	a := runnerStore{s.store, s, t.Context()}
	for _, change := range []func(){
		func() { c.Prompt = "updated"; _, err := s.Update(j.ID, c); check(t, err) },
		func() { check(t, s.SetEnabled(j.ID, false)); check(t, s.SetEnabled(j.ID, true)) },
		func() { check(t, s.RunNow(t.Context(), j.ID)) },
	} {
		*now = now.Add(time.Hour)
		due := a.DrainDue(*now, true)
		if len(due) != 1 {
			t.Fatal(due)
		}
		change()
		if a.RecordRun(j.ID, sdk.RunRecord{StartedAt: *now, Status: sdk.RunStatusRunning}) != ErrBusy {
			t.Fatal("stale claim")
		}
		a.dispatch(t.Context(), due[0])
		check(t, a.RecordRun(j.ID, sdk.RunRecord{StartedAt: *now, Status: sdk.RunStatusFailed}))
	}
	got, err := s.Get(j.ID)
	check(t, err)
	if calls != 1 || len(got.History) != 1 || got.History[0].Status != sdk.RunStatusSucceeded {
		t.Fatal(calls, got)
	}
}

// Exercise the SDK's immediate startup tick without sleeping for its poll interval.
func TestRestartDispatch(t *testing.T) {
	for _, plan := range []Plan{
		{Frequency: Hourly},
		{Frequency: Daily, Hour: 7, TimeZone: "UTC"},
		{Frequency: Custom, Cron: "0 7 * * SAT", TimeZone: "UTC"},
	} {
		t.Run(string(plan.Frequency), func(t *testing.T) {
			first, c, now := setup(t, nil)
			c.Plan = plan
			job, err := first.Create(c)
			check(t, err)
			check(t, first.Close())
			*now = job.NextFireAt.Add(time.Second)
			ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			s, err := open(func(_ context.Context, task Invocation) (string, error) {
				defer stop()
				if task.Config != c || task.ID != job.ID {
					t.Errorf("unexpected task %+v", task)
				}
				return "automatic", nil
			}, func() time.Time { return *now })
			check(t, err)
			check(t, s.Run(ctx))
			check(t, s.Close())
			reopened, err := Open(nil)
			check(t, err)
			defer reopened.Close()
			got, err := reopened.Get(job.ID)
			check(t, err)
			if !got.NextFireAt.After(*now) || len(got.History) != 1 || got.History[0].SessionID != "automatic" || got.History[0].Status != sdk.RunStatusSucceeded {
				t.Fatal(got)
			}
		})
	}
}

func TestPinnedAdmission(t *testing.T) {
	ready, resume := make(chan struct{}), make(chan struct{})
	s, c, _ := setup(t, func(ctx context.Context, run Invocation) (string, error) {
		close(ready)
		<-resume
		if err := run.Root.Validate(); err != nil {
			return "", err
		}
		return "wrong", nil
	})
	j, err := s.Create(c)
	check(t, err)
	done := make(chan error, 1)
	go func() { done <- s.RunNow(t.Context(), j.ID) }()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("not started")
	}
	check(t, os.Rename(c.Directory.Path, c.Directory.Path+".old"))
	check(t, os.Mkdir(c.Directory.Path, 0700))
	close(resume)
	if err := <-done; err != ErrDirectory {
		t.Fatal(err)
	}
	got, err := s.Get(j.ID)
	check(t, err)
	if len(got.History) != 1 || got.History[0].Error != ErrDirectory.Error() || got.History[0].SessionID != "" {
		t.Fatal(got)
	}
}
