package desktop

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/prefs"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/settings"
)

func TestMain(m *testing.M) { os.Exit(apptest.Run(m)) }

func awaitUI(t *testing.T, description string, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		var ok bool
		mygo.RunOnMain(func() { ok = check() })
		if ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

type approvalRunner struct {
	state.AppRunner
	notify func(runner.GlobalEvent)
}

func (r *approvalRunner) SubscribeGlobal(fn func(runner.GlobalEvent)) func() {
	r.notify = fn
	return func() { r.notify = nil }
}

func TestDesktopEditor(t *testing.T) {
	apptest.Reset()
	home := t.TempDir()
	t.Setenv("SPARROW_HOME", home)
	mygo.App.SetPath(mygo.PathUserData, home)
	defer mygo.App.SetPath(mygo.PathUserData, "")
	trustMgr := trust.NewMemoryManager()
	svc, err := settings.NewService(settings.Options{ConfigStore: config.NewMemoryStore(config.Config{Model: "original"}), Credentials: config.NewMemoryCredentialManager(), TrustMgr: trustMgr})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "desktop-prefs.json")
	preferences, err := prefs.NewService(path)
	if err != nil {
		t.Fatal(err)
	}
	source := &approvalRunner{}
	d := &desktop{opts: Options{Runner: source, Settings: svc, Updater: UnavailableUpdater{}, Prefs: preferences}}
	var searches int
	mygo.RunOnMain(func() { theme.Apply(theme.ModeLight, nil) })
	defer mygo.RunOnMain(func() { theme.Apply(theme.ModeSystem, nil) })
	off := d.bindPreferences()
	defer off()
	if theme.CurrentMode() != theme.ModeSystem {
		t.Fatal("startup did not restore system appearance")
	}
	mygo.RunOnMain(func() {
		d.work = mygo.NewWindow(mygo.WindowOptions{Title: "work", Content: ui.View(func() { ui.Text("workspace") })})
		d.commands.OnOpenSearch = func() { searches++ }
		mygo.App.SetMenu(d.menu())
		d.openSettings(home, state.SettingsModels)
	})
	defer mygo.RunOnMain(func() {
		if d.editor != nil {
			d.editor.win.Destroy()
		}
		d.work.Destroy()
	})
	awaitUI(t, "settings deep link", func() bool {
		return d.editor != nil && d.editor.st != nil && d.editor.st.DefaultModel.Peek() == "original" && d.editor.st.ActiveTab.Peek() == state.SettingsModels
	})
	var first *editor
	mygo.RunOnMain(func() {
		first = d.editor
		for _, it := range d.workItems {
			if it.IsEnabled() {
				t.Error("workspace menu left enabled")
			}
			it.Click(it, first.win)
		}
		if searches != 0 {
			t.Error("menu routed to background window")
		}
		d.enableWork(true)
		d.workItems[0].Click(d.workItems[0], d.work)
		if searches != 1 {
			t.Error("workspace search was not dispatched")
		}
		first.st.DefaultModel.Set("dirty")
		d.openSettings(home, "")
		d.openSettings(home, state.SettingsTrust)
	})
	awaitUI(t, "same editor", func() bool {
		return first == d.editor && first.st.ActiveTab.Peek() == state.SettingsTrust && first.st.DefaultModel.Peek() == "dirty"
	})
	if len(apptest.Windows()) != 2 {
		t.Fatal("duplicate editor")
	}
	if err := trustMgr.SetDecision(home, trust.Trusted); err != nil {
		t.Fatal(err)
	}
	mygo.RunOnMain(func() { source.notify(runner.GlobalEvent{DirectoryTrustChanged: true}) })
	awaitUI(t, "approval trust event", func() bool {
		dirs := first.st.TrustedDirs.Peek()
		return len(dirs) == 1 && dirs[0].Decision == trust.Trusted && first.st.DefaultModel.Peek() == "dirty"
	})
	if err := trustMgr.Forget(home); err != nil {
		t.Fatal(err)
	}
	mygo.RunOnMain(func() { d.openSettings(home, "") })
	awaitUI(t, "same project refresh", func() bool { return len(first.st.TrustedDirs.Peek()) == 0 && first.st.DefaultModel.Peek() == "dirty" })
	mygo.RunOnMain(func() { focus(d.work) })
	if err := trustMgr.SetDecision(home, trust.Trusted); err != nil {
		t.Fatal(err)
	}
	mygo.RunOnMain(func() { focus(first.win) })
	awaitUI(t, "focus refresh", func() bool { return len(first.st.TrustedDirs.Peek()) == 1 && first.st.DefaultModel.Peek() == "dirty" })
	mygo.RunOnMain(func() {
		e := &mygo.QuitEvent{}
		d.beforeQuit(e)
		if !e.DefaultPrevented() {
			t.Error("quit discarded edits")
		}
		ending := &mygo.QuitEvent{SessionEnding: true}
		d.beforeQuit(ending)
		if ending.DefaultPrevented() {
			t.Error("blocked OS shutdown")
		}
	})
	awaitUI(t, "quit guard", first.st.PendingLeave.Peek)
	mygo.RunOnMain(first.st.ClearLeaveAction)
	awaitUI(t, "cancel", func() bool { return !first.ctx.FocusInOverlay() })
	first.win.Close()
	awaitUI(t, "close guard", first.st.PendingLeave.Peek)
	mygo.RunOnMain(func() {
		first.st.ClearLeaveAction()
		first.st.DiscardDefaults()
	})
	awaitUI(t, "cancel close", func() bool { return !first.ctx.FocusInOverlay() })
	mygo.RunOnMain(func() { d.applyTheme(first, theme.ModeDark) })
	awaitUI(t, "theme save", func() bool {
		return !first.st.Saving.Peek() && first.mode.Peek() == theme.ModeDark && theme.CurrentMode() == theme.ModeDark
	})
	if preferences.Get().ThemeMode != "dark" {
		t.Fatal("theme was not saved")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	mygo.RunOnMain(func() { d.applyTheme(first, theme.ModeLight) })
	awaitUI(t, "theme rollback", func() bool {
		return !first.st.Saving.Peek() && first.st.ErrorMsg.Peek() != "" && first.mode.Peek() == theme.ModeDark && theme.CurrentMode() == theme.ModeDark
	})
	first.win.Close()
	awaitUI(t, "editor closed", func() bool { return d.editor == nil && first.win.IsDestroyed() && d.work.IsFocused() })
	mygo.RunOnMain(func() {
		d.openSettings(home, state.SettingsAbout)
		first.post(func() { t.Error("late callback ran on disposed window") })
	})
	awaitUI(t, "new editor", func() bool {
		return d.editor != nil && d.editor != first && d.editor.st != nil && d.editor.st.ActiveTab.Peek() == state.SettingsAbout && !d.editor.st.Loading.Peek()
	})
}
