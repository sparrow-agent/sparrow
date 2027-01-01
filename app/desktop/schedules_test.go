package desktop

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
	"github.com/sparrow-agent/sparrow/core/schedule"

	"github.com/sparrow-agent/sparrow/core/runner"
)

func TestScheduledCount(t *testing.T) {
	statuses := map[string]runner.SessionStatus{"active": {State: runner.StateRunning}, "approval": {State: runner.StateAwaitingApproval, PendingApprovals: 2}, "creating": {State: runner.StateIdle}}
	if n := countScheduled([]string{"active", "approval", "creating", ""}, statuses); n != 2 {
		t.Fatalf("counted %d extra runs", n)
	}
}

// Start behind a failed load (as at a hidden login launch), then restore a
// due task. No workspace is required to dispatch or cancel it.
func TestScheduleControllerRetryWithoutWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SPARROW_HOME", home)
	path := filepath.Join(home, "desktop-schedules.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	jobs, err := schedule.Open(func(ctx context.Context, run schedule.Invocation) (string, error) {
		close(started)
		<-ctx.Done()
		return "session", ctx.Err()
	})
	if err != schedule.ErrStorage {
		t.Fatal(err)
	}
	defer jobs.Close()
	d := desktop{opts: Options{Schedules: jobs}}
	d.startSchedules()
	defer d.stopSchedules()
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	dir, err := schedule.ConfirmDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fs, err := sdk.NewFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	fs.Now = func() time.Time { return time.Now().Add(-time.Hour - time.Second) }
	job, err := fs.Create(sdk.CreateJobInput{Name: "daily", Prompt: "test", Model: "demo", WorkingDir: dir.Path, Kind: sdk.KindInterval, IntervalSeconds: 3600, Metadata: map[string]string{"provider": "test", "directory": dir.Identity, "frequency": "hourly"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = jobs.Retry(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduler did not recover")
	}
	if err := jobs.Abort(job.ID); err != nil {
		t.Fatal(err)
	}
}
