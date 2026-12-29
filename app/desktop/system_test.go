package desktop

import (
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/prefs"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type pendingRunner struct {
	windowRunner
	refs []runner.ApprovalRef
}

func (r *pendingRunner) PendingRequests() []runner.ApprovalRef { return r.refs }
func (r *pendingRunner) ActiveStatuses() map[string]runner.SessionStatus {
	m := map[string]runner.SessionStatus{}
	for _, ref := range r.refs {
		st := m[ref.SessionID]
		st.PendingApprovals++
		st.State = runner.StateAwaitingApproval
		m[ref.SessionID] = st
	}
	return m
}
func (r *pendingRunner) Snapshot(string) (*runner.SessionSnapshot, error) {
	return nil, runner.ErrSessionNotOpen
}

func TestSystemApprovalClick(t *testing.T) {
	apptest.Reset()
	mygo.App.SetPath(mygo.PathUserData, t.TempDir())
	defer mygo.App.SetPath(mygo.PathUserData, "")
	p, _ := prefs.NewService("")
	r := &pendingRunner{refs: []runner.ApprovalRef{{SessionID: "private-session", ApprovalID: "private-request", Order: 1}, {SessionID: "private-session", ApprovalID: "other", Order: 2}}}
	r.release = make(chan struct{})
	close(r.release)
	d := &desktop{opts: Options{Runner: r, Prefs: p, Updater: UnavailableUpdater{}}}
	off := mygo.App.OnNotificationClick(d.notificationClick)
	defer off()
	mygo.RunOnMain(func() {
		d.ready = true
		d.refreshStatuses()
		if apptest.Badge() != "2" {
			t.Error("expected two requests")
		}
		ev := runner.GlobalEvent{SessionID: "private-session", ApprovalID: "private-request", ApprovalOrder: 1}
		d.notify(ev)
		d.notify(ev)
	})
	defer mygo.RunOnMain(func() {
		d.stopSystem()
		for len(d.windows) > 0 {
			d.windows[0].win.Destroy()
		}
	})
	awaitUI(t, "notification", func() bool { return len(apptest.Notifications()) == 1 })
	n := apptest.Notifications()[0]
	if strings.Contains(n.Body+n.Title+n.Group+n.ID, "private") {
		t.Error("notification leaked identity")
	}
	apptest.ClickNotification(n.ID)
	awaitUI(t, "click opens exact approval", func() bool {
		return len(d.windows) == 1 && d.windows[0].store != nil && d.windows[0].store.Chat.ScrollToApproval.Peek().ApprovalID == "private-request"
	})
	mygo.RunOnMain(func() {
		r.refs = nil
		d.refreshStatuses()
		if apptest.Badge() != "" {
			t.Error("stale badge")
		}
		d.notificationClick(n.ID)
	})
}

func TestTerminalNotificationPolicy(t *testing.T) {
	p := prefs.Preferences{NotificationsEnabled: true, NotifyOnComplete: true, NotifyOnError: true}
	for _, outcome := range []runner.RunOutcome{runner.RunCompleted, runner.RunFailed, runner.RunAborted} {
		ev := runner.GlobalEvent{Outcome: outcome}
		if (notificationBody(ev, p) == "") != (outcome == runner.RunAborted) {
			t.Fatal(outcome)
		}
		if notificationBody(ev, prefs.Preferences{}) != "" {
			t.Error("ignored disabled notifications")
		}
	}
}

func TestShortcutConflictAndReveal(t *testing.T) {
	apptest.Reset()
	dir := t.TempDir()
	p, _ := prefs.NewService("")
	d := &desktop{opts: Options{Prefs: p}}
	e := &editor{}
	const conflict = "CmdOrCtrl+Shift+L"
	mygo.RunOnMain(func() {
		if !d.register(p.Get().GlobalShortcut) {
			t.Error("default shortcut unavailable")
		}
		if err := mygo.GlobalShortcut.Register(conflict, func() {}); err != nil {
			t.Error(err)
		}
		e.win = mygo.NewWindow(mygo.WindowOptions{Content: ui.View(func() {
			e.ctx = ui.Current()
			e.notificationHint = ui.NewSignal("")
			e.st = state.NewSettingsState(nil)
			ui.OnCleanup(e.st.Dispose)
			e.controls = d.controls(e)
			ui.Text("settings")
		})})
	})
	defer mygo.RunOnMain(func() { mygo.GlobalShortcut.Unregister(conflict); d.stopSystem(); e.win.Destroy() })
	awaitUI(t, "controls", func() bool { return e.controls != nil })
	mygo.RunOnMain(func() {
		e.controls.SetKey(conflict)
		if d.shortcut != p.Get().GlobalShortcut || !mygo.GlobalShortcut.IsRegistered(d.shortcut) || e.controls.ShortcutHint.Peek() == "" {
			t.Error("lost original shortcut")
		}
		e.controls.SetKey("")
		components.RevealDirectory(e.ctx, dir)
	})
	awaitUI(t, "reveal", func() bool { return len(apptest.Revealed()) == 1 && apptest.Revealed()[0] == dir })
	awaitUI(t, "rollback on disk failure", func() bool {
		return !e.st.Saving.Peek() && d.shortcut == p.Get().GlobalShortcut && mygo.GlobalShortcut.IsRegistered(d.shortcut)
	})
}

func TestLateOutcomeAfterDeletion(t *testing.T) {
	apptest.Reset()
	p, _ := prefs.NewService("")
	r := &statusRunner{}
	d := &desktop{opts: Options{Runner: r, Prefs: p}}
	mygo.RunOnMain(func() { d.observeStatuses() })
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-release
		r.listeners[0](runner.GlobalEvent{SessionID: "gone", RunID: 7, Outcome: runner.RunCompleted})
	}()
	r.listeners[0](runner.GlobalEvent{SessionID: "gone", Deleted: true, RunID: 8})
	awaitUI(t, "delete watermark", func() bool { return d.deletedAt["gone"] == 8 })
	close(release)
	<-done
	mygo.RunOnMain(func() {
		if len(d.notes) != 0 || d.latestRun["gone"] != 0 {
			t.Error("deleted session resurrected")
		}
	})
}

func TestPendingEntryRespectsOverlay(t *testing.T) {
	apptest.Reset()
	mygo.App.SetPath(mygo.PathUserData, t.TempDir())
	defer mygo.App.SetPath(mygo.PathUserData, "")
	r := &windowRunner{}
	d := &desktop{opts: Options{Runner: r, Updater: UnavailableUpdater{}}}
	var w *workspace
	mygo.RunOnMain(func() { d.newWork(""); w = d.windows[0] })
	defer mygo.RunOnMain(func() { w.win.Destroy() })
	awaitUI(t, "mounted", func() bool { return w.store != nil })
	mygo.RunOnMain(func() { w.store.Sidebar.SearchOpen.Set(true) })
	awaitUI(t, "modal", w.ctx.FocusInOverlay)
	mygo.RunOnMain(d.showPending)
	mygo.RunOnMain(func() {
		if !w.store.Sidebar.SearchOpen.Peek() || w.store.Sidebar.PendingOpen.Peek() {
			t.Error("replaced open dialog")
		}
		w.store.Sidebar.SearchOpen.Set(false)
	})
	awaitUI(t, "closed", func() bool { return !w.ctx.FocusInOverlay() })
	mygo.RunOnMain(d.showPending)
	awaitUI(t, "pending", w.store.Sidebar.PendingOpen.Peek)
}
