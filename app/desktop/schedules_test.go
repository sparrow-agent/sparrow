package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"
	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
	"github.com/sparrow-agent/sparrow/core/prefs"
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

func TestQuitFailureIsIndependentOfWindow(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
	}{{context.DeadlineExceeded, "尚未结束"}, {schedule.ErrStorage, "未保存"}} {
		msg := quitFailure(tc.err)
		if msg.Parent != nil || !strings.Contains(msg.Message, "未能退出") || !strings.Contains(msg.Detail, tc.reason) || !strings.Contains(msg.Detail, "继续运行") {
			t.Fatal(msg)
		}
	}
}

func TestDrainFailureInTray(t *testing.T) {
	apptest.Reset()
	defer apptest.Reset()
	mygo.App.SetPath(mygo.PathUserData, t.TempDir())
	defer mygo.App.SetPath(mygo.PathUserData, "")
	prefsSvc, _ := prefs.NewService("")
	d := &desktop{opts: Options{Runner: &windowRunner{}, Prefs: prefsSvc, Updater: UnavailableUpdater{}}}
	resume := func() { t.Error("exit resumed despite failure") }
	mygo.RunOnMain(func() {
		d.finishDrain(nil, true, resume, context.DeadlineExceeded)
		d.newWork("")
	})
	defer mygo.RunOnMain(func() { d.windows[0].win.Destroy() })
	awaitUI(t, "mounted", func() bool { return d.windows[0].store != nil })
	mygo.RunOnMain(func() {
		w := d.windows[0]
		w.win.Hide()
		w.store.Draining.Set(true)
		d.finishDrain(d.windows, true, resume, schedule.ErrStorage)
		if d.draining || w.store.Draining.Peek() {
			t.Error("draining after error")
		}
	})
	dialogs := apptest.Dialogs()
	if len(dialogs) != 2 {
		t.Fatalf("got %d dialogs", len(dialogs))
	}
	for _, dlg := range dialogs {
		if dlg.Message == nil || dlg.Message.Message != "Sparrow 未能退出" {
			t.Fatal(dlg)
		}
	}
}

func TestNotificationOpensScheduleWithoutWindow(t *testing.T) {
	apptest.Reset()
	t.Setenv("SPARROW_HOME", t.TempDir())
	mygo.App.SetPath(mygo.PathUserData, t.TempDir())
	defer mygo.App.SetPath(mygo.PathUserData, "")
	p, _ := prefs.NewService("")
	jobs, err := schedule.Open(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	d := &desktop{opts: Options{Schedules: jobs, Runner: &windowRunner{}, Prefs: p, Updater: UnavailableUpdater{}}}
	off := mygo.App.OnNotificationClick(d.notificationClick)
	defer off()
	defer mygo.RunOnMain(func() {
		d.stopSystem()
		for len(d.windows) > 0 {
			d.windows[0].win.Destroy()
		}
	})
	mygo.RunOnMain(func() { d.notifyTask("private-id") })
	awaitUI(t, "task failure notification", func() bool { return len(apptest.Notifications()) == 1 })
	n := apptest.Notifications()[0]
	if strings.Contains(n.Title+n.Group+n.Body+n.ID, "private-id") {
		t.Fatal("leaked task ID")
	}
	apptest.ClickNotification(n.ID)
	awaitUI(t, "tasks visible", func() bool {
		if len(d.windows) == 0 {
			return false
		}
		a := d.windows[0].store
		return a != nil && a.ScheduleVisible != nil && a.ScheduleVisible.Peek()
	})
}

func TestQuitConsentAfterDrain(t *testing.T) {
	w := new(workspace)
	before := quitConsent{drafts: map[*workspace]bool{w: true}, installed: true, sessions: map[string]runner.SessionStatus{"scheduled": {State: runner.StateRunning}, "chat": {State: runner.StateAwaitingApproval, PendingApprovals: 1}}}
	next := quitConsent{drafts: before.drafts, installed: true, sessions: map[string]runner.SessionStatus{"chat": before.sessions["chat"]}}
	if !before.covers(next) {
		t.Fatal("completed schedule triggered second confirmation")
	}
	before.approvals = map[runner.ApprovalRef]bool{{SessionID: "chat", ApprovalID: "a"}: true}
	next.approvals = map[runner.ApprovalRef]bool{{SessionID: "chat", ApprovalID: "b"}: true}
	if before.covers(next) {
		t.Fatal("replacement approval bypassed confirmation")
	}
	next.approvals = nil
	next.sessions["chat"] = runner.SessionStatus{State: runner.StateAwaitingApproval, PendingApprovals: 2}
	if before.covers(next) {
		t.Fatal("additional approval bypassed confirmation")
	}
	next.sessions = map[string]runner.SessionStatus{"other": before.sessions["chat"]}
	if before.covers(next) {
		t.Fatal("different session bypassed confirmation")
	}
	next.sessions = nil
	next.drafts = map[*workspace]bool{new(workspace): true}
	if before.covers(next) {
		t.Fatal("different draft window bypassed confirmation")
	}
}

func TestQuitConsentReplacedOperation(t *testing.T) {
	for _, state := range []runner.RunState{runner.StateRunning, runner.StateCompacting, runner.StateAwaitingApproval} {
		consent := func(id uint64) quitConsent {
			return quitConsent{sessions: map[string]runner.SessionStatus{"same": {State: state, OperationID: id}}}
		}
		first := consent(1)
		if !first.covers(consent(1)) || first.covers(consent(2)) || !first.covers(quitConsent{}) {
			t.Fatal(state)
		}
	}
}
