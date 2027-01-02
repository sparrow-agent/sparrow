package desktop

import (
	"context"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type reminderRunner struct {
	windowRunner
	paused         bool
	snapshotPaused bool
}

func (r *reminderRunner) SetReminderGuard(func(context.Context, string, func()) bool) {}
func (r *reminderRunner) PauseReminders()                                             { r.paused = true }
func (r *reminderRunner) ResumeReminders()                                            { r.paused = false }
func (r *reminderRunner) ActiveStatuses() map[string]runner.SessionStatus {
	r.snapshotPaused = r.paused
	return map[string]runner.SessionStatus{"one": {State: runner.StateIdle, HasReminders: true}}
}

func TestQuitWithIdleReminder(t *testing.T) {
	apptest.Reset()
	mygo.RunOnMain(func() {
		r := &reminderRunner{}
		d := &desktop{opts: Options{Runner: r}}
		apptest.AnswerMessage(mygo.MessageResult{Button: 0})
		d.beforeQuit(&mygo.QuitEvent{})
		if d.ending || r.paused || !r.snapshotPaused {
			t.Error("cancel should restore reminders after paused snapshot")
		}
		apptest.AnswerMessage(mygo.MessageResult{Button: 1})
		d.beforeQuit(&mygo.QuitEvent{})
		if !d.ending || !r.paused {
			t.Error("quit should keep reminder paused")
		}
	})
}

func TestReminderAdmission(t *testing.T) {
	apptest.Reset()
	d := &desktop{}
	called := false
	if !d.allowReminder(t.Context(), "background", func() { called = true }) || !called {
		t.Fatal("missing admission")
	}
	mygo.RunOnMain(func() { d.confirming = true })
	if d.allowReminder(t.Context(), "background", func() { t.Error("admitted during confirmation") }) {
		t.Fatal("incorrect guard")
	}
}
