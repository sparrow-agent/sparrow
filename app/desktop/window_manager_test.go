package desktop

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/prefs"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type windowRunner struct {
	state.AppRunner
	starts  atomic.Int32
	release chan struct{}
}

func (r *windowRunner) ActiveStatuses() map[string]runner.SessionStatus { return nil }
func (r *windowRunner) SubscribeGlobal(func(runner.GlobalEvent)) func() { return func() {} }
func (r *windowRunner) OpenSession(ctx context.Context, id string, _ runner.OpenOptions) (*runner.SessionSnapshot, error) {
	r.starts.Add(1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.release:
	}
	return &runner.SessionSnapshot{SessionID: id}, nil
}
func (r *windowRunner) SubscribeSnapshot(id string, _ func(runner.SessionEvent)) (*runner.SessionSnapshot, func(), error) {
	return &runner.SessionSnapshot{SessionID: id}, func() {}, nil
}
func (r *windowRunner) PinSession(string, string) {}
func (r *windowRunner) UnpinOwner(string)         {}

func TestWorkWindows(t *testing.T) {
	apptest.Reset()
	home := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, home)
	defer mygo.App.SetPath(mygo.PathUserData, "")
	p, _ := prefs.NewService("")
	r := &windowRunner{release: make(chan struct{})}
	d := &desktop{opts: Options{Runner: r, Prefs: p, Updater: UnavailableUpdater{}}}
	var a, b *workspace
	mygo.RunOnMain(func() { d.newWork(""); a = d.windows[0]; d.newWork(home); b = d.windows[0] })
	defer mygo.RunOnMain(func() {
		for len(d.windows) > 0 {
			d.windows[0].win.Destroy()
		}
	})
	awaitUI(t, "second project", func() bool { return a.store != nil && b.store != nil && b.store.Composer.DraftCwd.Peek() == home })
	mygo.RunOnMain(func() {
		b.store.Composer.Draft.Set("keep")
		a.store.Sidebar.OpenSession("one")
		b.store.Sidebar.OpenPendingApproval("one", "approval")
		if d.owner("one") != a || b.store.Chat.OwnsSession("one") {
			t.Error("competing reservation")
		}
	})
	close(r.release)
	awaitUI(t, "target bound", func() bool { return a.store.Chat.SessionID.Peek() == "one" })
	mygo.RunOnMain(func() {
		if !d.reminderIdle("one") {
			t.Error("unrelated draft blocked reminder")
		}
		a.store.Composer.Draft.Set("typing")
		if d.reminderIdle("one") || !d.reminderIdle("other") {
			t.Error("wrong session guard")
		}
		a.store.Composer.Draft.Set("")
		gen := a.store.Sidebar.NextNavigation()
		b.store.Sidebar.OpenPendingApproval("one", "approval")
		if a.store.Sidebar.IsLatestNavigation(gen) {
			t.Error("stale creation still allowed after cross-window navigation")
		}
		if r.starts.Load() != 1 || b.store.Composer.Draft.Peek() != "keep" || a.store.Chat.ScrollToApproval.Peek().ApprovalID != "approval" {
			t.Error("duplicate open, lost draft or wrong approval")
		}
		b.store.Composer.OnSessionSwitching("", "other")
		if !b.store.Composer.HasUnsent() {
			t.Error("missed inactive draft")
		}
		apptest.AnswerMessage(mygo.MessageResult{Button: 0})
		b.win.Close()
		if b.win.IsDestroyed() {
			t.Error("cancel discarded draft")
		}
		apptest.AnswerMessage(mygo.MessageResult{Button: 1})
		b.win.Close()
		if !b.win.IsDestroyed() || d.work != a.win {
			t.Error("wrong remaining workspace")
		}
		a.win.Close()
		if a.win.IsDestroyed() || a.win.IsVisible() || d.owner("one") != a {
			t.Error("last close released ownership")
		}
		d.restore()
		if !a.win.IsVisible() {
			t.Error("restore did not show workspace")
		}
	})
}

type statusRunner struct {
	windowRunner
	listeners []func(runner.GlobalEvent)
	waiting   bool
}

func (r *statusRunner) ActiveStatuses() map[string]runner.SessionStatus {
	if !r.waiting {
		return nil
	}
	return map[string]runner.SessionStatus{"test": {SessionID: "test", State: runner.StateAwaitingApproval, PendingApprovals: 1}}
}
func (r *statusRunner) Snapshot(string) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}
func (r *statusRunner) SubscribeGlobal(fn func(runner.GlobalEvent)) func() {
	// Publish after B captured its constructor snapshot but before it subscribes.
	if len(r.listeners) == 2 {
		r.change(true)
	}
	r.listeners = append(r.listeners, fn)
	return func() {}
}
func (r *statusRunner) change(wait bool) {
	r.waiting = wait
	st := r.ActiveStatuses()["test"]
	for _, fn := range r.listeners {
		fn(runner.GlobalEvent{SessionID: "test", Status: &st})
	}
}

func TestPendingDuringMount(t *testing.T) {
	apptest.Reset()
	mygo.App.SetPath(mygo.PathUserData, t.TempDir())
	defer mygo.App.SetPath(mygo.PathUserData, "")
	r := &statusRunner{}
	d := &desktop{opts: Options{Runner: r, Updater: UnavailableUpdater{}}}
	mygo.RunOnMain(func() {
		d.observeStatuses()
		d.newWork("")
		d.newWork("")
	})
	defer mygo.RunOnMain(func() {
		for len(d.windows) > 0 {
			d.windows[0].win.Destroy()
		}
	})
	check := func(expected int) {
		awaitUI(t, "shared approvals", func() bool {
			if len(r.listeners) != 3 || d.pending != expected {
				return false
			}
			for _, w := range d.windows {
				if w.store == nil || len(w.store.Sidebar.PendingApprovalsPeek()) != expected || state.CountPending(w.store.Sidebar.Statuses.Peek()) != expected {
					return false
				}
			}
			return true
		})
	}
	check(1)
	mygo.RunOnMain(func() { r.change(false) })
	check(0)
}

func TestTerminalWindowClose(t *testing.T) {
	apptest.Reset()
	home := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, home)
	defer mygo.App.SetPath(mygo.PathUserData, "")
	p, _ := prefs.NewService("")
	d := &desktop{opts: Options{Runner: &windowRunner{}, Prefs: p, Updater: UnavailableUpdater{}}}
	var a, b *workspace
	mygo.RunOnMain(func() { d.newWork(""); a = d.windows[0]; d.newWork(""); b = d.windows[0] })
	defer mygo.RunOnMain(func() {
		for len(d.windows) > 0 {
			d.windows[0].win.Destroy()
		}
	})
	awaitUI(t, "mounted", func() bool { return a.store != nil && b.store != nil })
	done := make(chan struct{})
	var stops int
	mygo.RunOnMain(func() {
		saving := true
		a.store.ScheduleSaving = func() bool { return saving }
		a.win.Close()
		quit := &mygo.QuitEvent{}
		d.beforeQuit(quit)
		if a.win.IsDestroyed() || !quit.DefaultPrevented() || d.ending {
			t.Error("task save did not block close/quit")
		}
		saving = false
		a.store.ActiveTerminals = func(string) []state.ActiveTerminal {
			return []state.ActiveTerminal{{Name: "other", Stop: func() <-chan struct{} { t.Error("wrong window"); return done }}}
		}
		b.store.ActiveTerminals = func(string) []state.ActiveTerminal {
			return []state.ActiveTerminal{{Name: "tab", Stop: func() <-chan struct{} { stops++; return done }}}
		}
		apptest.AnswerMessage(mygo.MessageResult{Button: 0})
		e := &mygo.QuitEvent{}
		d.beforeQuit(e)
		if !e.DefaultPrevented() || stops != 0 {
			t.Error("quit cancellation")
		}
		apptest.AnswerMessage(mygo.MessageResult{Button: 0})
		b.win.Close()
		if stops != 0 || b.win.IsDestroyed() {
			t.Error("window cancellation")
		}
		apptest.AnswerMessage(mygo.MessageResult{Button: 1})
		b.win.Close()
		if stops != 1 || b.win.IsDestroyed() || !b.store.Draining.Peek() {
			t.Error("did not wait")
		}
	})
	close(done)
	awaitUI(t, "close after cleanup", func() bool { return b.win.IsDestroyed() && !a.win.IsDestroyed() && !d.draining })
}
