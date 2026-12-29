package state

import (
	"context"
	"os"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/settings"
)

// AppRunner aggregates the runner methods consumed across Sidebar, Chat, and Composer.
type AppRunner interface {
	ChatRunner
	SidebarRunner
	ComposerRunner
}

var _ AppRunner = (*runner.SessionManager)(nil)

// AppStore wires together SidebarState, ChatState, ComposerState, and SettingsState
// for the desktop shell window.
type AppStore struct {
	Runner     AppRunner
	Projects   SidebarProjects
	Catalog    *config.Catalog
	Sidebar    *SidebarState
	Chat       *ChatState
	Composer   *ComposerState
	Settings   *SettingsState
	ActivePane *ui.Signal[string]

	settingsSvc   SettingsService
	unsubSettings func()
	mu            sync.Mutex
	ctx           *ui.Context
	disposed      atomic.Bool

	prevSessionID string
	lastConfigRev uint64
}

// NewAppStore constructs and cross-wires the application-level reactive stores
// using catalog defaults.
func NewAppStore(r AppRunner, proj SidebarProjects, catalog *config.Catalog) *AppStore {
	return NewAppStoreWithSettings(r, proj, config.Config{}, catalog, nil)
}

// NewAppStoreWithConfig constructs and cross-wires the application-level
// reactive stores, restricting the model picker to appCfg.Models (matching
// CLI /model) and seeding defaults from appCfg when configured.
func NewAppStoreWithConfig(r AppRunner, proj SidebarProjects, appCfg config.Config, catalog *config.Catalog) *AppStore {
	return NewAppStoreWithSettings(r, proj, appCfg, catalog, nil)
}

// NewAppStoreWithSettings constructs and cross-wires all application-level
// stores, subscribing to settingsSvc (when non-nil) for live config hot-reload.
func NewAppStoreWithSettings(r AppRunner, proj SidebarProjects, appCfg config.Config, catalog *config.Catalog, settingsSvc SettingsService) *AppStore {
	app := &AppStore{
		Runner:      r,
		Projects:    proj,
		Catalog:     catalog,
		ActivePane:  ui.NewSignal("chat"),
		settingsSvc: settingsSvc,
	}
	if settingsSvc != nil {
		app.Settings = NewSettingsState(settingsSvc)
	}

	onSessionDeleted := func(sessionID string) {
		if app.prevSessionID == sessionID {
			app.prevSessionID = ""
		}
		if app.Sidebar.ActiveSessionID.Peek() == sessionID {
			app.Sidebar.ActiveSessionID.Set("")
		}
		app.Composer.OnSessionDeleted(sessionID)
	}

	app.Chat = NewChatState(r, ChatStateOptions{
		OnMissingCwd: func(sessionID string, err *session.MissingCwdError) {
			app.Sidebar.ShowMissingCwd(sessionID, err)
		},
		OnSessionSynced: func(snap *runner.SessionSnapshot) {
			if snap == nil {
				return
			}
			prevID := app.prevSessionID
			app.prevSessionID = snap.SessionID
			app.Sidebar.ActiveSessionID.Set(snap.SessionID)
			if prevID != snap.SessionID {
				app.Composer.OnSessionSwitching(prevID, snap.SessionID)
			}
			app.Composer.SyncSessionModel(snap.Model, snap.Provider, snap.ThinkingLevel)
		},
		OnStatusSynced: func(st runner.SessionStatus) {
			app.Composer.SyncSessionModel(st.Model, st.Provider, st.ThinkingLevel)
		},
		OnSessionDeleted: onSessionDeleted,
		OnSessionForked: func(summary *session.Summary) {
			if summary == nil {
				return
			}
			app.Sidebar.Refresh()
			goFn := func() {
				app.ShowChat()
				app.Chat.OpenAndBind(summary.ID, runner.OpenOptions{})
			}
			if app.interceptSettingsLeave(goFn) {
				return
			}
			goFn()
		},
		OnStartBranchEdit: func(target *BranchEditTarget) {
			if target == nil {
				return
			}
			app.Composer.EnterBranchEdit(target.OriginalText)
		},
		OnCancelBranchEdit: func(restoreDraft bool) {
			app.Composer.ExitBranchEdit(restoreDraft)
		},
	})

	app.Composer = NewComposerStateWithConfig(r, app.Chat, appCfg, catalog)

	app.Sidebar = NewSidebarState(r, proj, SidebarOptions{
		OnNavigationStart: func() {
			app.Chat.CancelPendingOpen()
		},
		OnBeforeNewSession: app.interceptSettingsLeave,
		OnNewDraft:         app.StartNewDraft,
		OnOpenSession: func(id string, opts runner.OpenOptions) {
			goFn := func() {
				app.ShowChat()
				app.Chat.OpenAndBind(id, opts)
			}
			if app.interceptSettingsLeave(goFn) {
				return
			}
			goFn()
		},
		OnOpenPendingApproval: func(id, approvalID string) {
			goFn := func() {
				app.ShowChat()
				if app.Chat.SessionID.Peek() == id {
					app.Chat.RequestScrollToApprovalID(id, approvalID, false)
					return
				}
				app.Chat.OpenAndScrollToApproval(id, approvalID, runner.OpenOptions{})
			}
			if app.interceptSettingsLeave(goFn) {
				return
			}
			goFn()
		},
		OnSessionCreated: func(snap *runner.SessionSnapshot) {
			goFn := func() {
				app.ShowChat()
				app.Chat.BindExisting(snap)
				app.Composer.FocusInput()
			}
			if app.interceptSettingsLeave(goFn) {
				return
			}
			goFn()
		},
		OnSessionDeleted: onSessionDeleted,
		OnGroupsLoaded: func(groups []projects.ProjectView) {
			app.Composer.SeedDefaultDraftCwd(groups)
		},
		ResolveNewSessionDefaults: func() (ModelSelection, bool) {
			return app.Composer.DefaultNewSessionSelection()
		},
		SnapshotSession: r.Snapshot,
	})

	var statDir func(dir string) bool
	if _, isReal := proj.(*projects.Service); isReal {
		statDir = func(dir string) bool {
			info, err := os.Stat(dir)
			return err == nil && info.IsDir()
		}
	}

	app.Composer.SetDraftLauncher(&DraftSessionLauncher{
		BeginNavigation:    app.Sidebar.NextNavigation,
		IsLatestNavigation: app.Sidebar.IsLatestNavigation,
		CreateSession: func(ctx context.Context, cwd string, sel ModelSelection) (*runner.SessionSnapshot, error) {
			if proj != nil {
				if err := proj.RegisterProject(cwd); err != nil {
					return nil, err
				}
			}
			return r.CreateSession(ctx, runner.CreateOptions{
				Cwd:           cwd,
				Model:         sel.ID,
				Provider:      sel.Provider,
				ThinkingLevel: sel.ThinkingLevel,
			})
		},
		RefreshList: app.Sidebar.Refresh,
		OnSessionReady: func(snap *runner.SessionSnapshot, navGen uint64) {
			if !app.Sidebar.IsLatestNavigation(navGen) {
				return
			}
			goFn := func() {
				if !app.Sidebar.IsLatestNavigation(navGen) {
					return
				}
				app.ShowChat()
				app.Chat.BindExisting(snap)
				app.Composer.FocusInput()
			}
			if app.interceptSettingsLeave(goFn) {
				return
			}
			goFn()
		},
		StatDir: statDir,
	})

	if settingsSvc != nil {
		app.unsubSettings = settingsSvc.Subscribe(func(ev settings.ChangeEvent) {
			app.handleSettingsChange(ev)
		})
	}

	return app
}

func (a *AppStore) handleSettingsChange(ev settings.ChangeEvent) {
	if a.disposed.Load() {
		return
	}
	a.mu.Lock()
	c := a.ctx
	a.mu.Unlock()
	if c == nil {
		return
	}
	c.Post(func() {
		if a.disposed.Load() {
			return
		}
		if ev.Snapshot.Revision > 0 && ev.Snapshot.Revision < a.lastConfigRev {
			return
		}
		if ev.Snapshot.Revision > a.lastConfigRev {
			a.lastConfigRev = ev.Snapshot.Revision
		}
		a.Catalog = ev.Snapshot.Catalog
		a.Composer.ReloadConfig(ev.Snapshot.Config, ev.Snapshot.Catalog)
		if a.Settings != nil {
			a.Settings.ApplyExternalSnapshot(ev.Snapshot)
		}
	})
}

// OpenSettings switches the main workspace pane to the Settings center without
// disposing the active ChatState, and triggers an async refresh unless already
// on Settings with unsaved default edits (to avoid clobbering dirty drafts).
func (a *AppStore) OpenSettings() {
	if a.disposed.Load() {
		return
	}
	alreadyOpen := a.ActivePane.Peek() == "settings"
	a.ActivePane.Set("settings")
	if a.Settings == nil {
		return
	}
	if alreadyOpen && a.Settings.DefaultsDirty.Peek() {
		return
	}
	cwd := a.Chat.Cwd.Peek()
	if cwd == "" {
		cwd = a.Composer.DraftCwd.Peek()
	}
	a.Settings.RefreshAll(cwd)
}

// ShowChat switches the main workspace pane back to the active conversation view.
func (a *AppStore) ShowChat() {
	if a.disposed.Load() {
		return
	}
	a.ActivePane.Set("chat")
}

// RequestShowChat switches back to the chat pane (running after once visible),
// intercepting through the Settings unsaved-defaults guard when active.
func (a *AppStore) RequestShowChat(after func()) {
	if a.disposed.Load() {
		return
	}
	goFn := func() {
		a.ShowChat()
		if after != nil {
			after()
		}
	}
	if a.interceptSettingsLeave(goFn) {
		return
	}
	goFn()
}

func (a *AppStore) interceptSettingsLeave(fn func()) bool {
	if a.ActivePane.Peek() != "settings" || a.Settings == nil {
		return false
	}
	return a.Settings.RequestLeave(fn)
}

// StartNewDraft switches to the cold-launch New Session draft view, invalidating
// any in-flight Create/Open/Fork navigation so stale callbacks cannot hijack the
// new draft, while preserving the current session's working directory as target.
func (a *AppStore) StartNewDraft() {
	if a.disposed.Load() {
		return
	}
	goFn := func() {
		// Advance Sidebar.navGen AND cancel pending ChatState.OpenAndBind atomically.
		a.Sidebar.NextNavigation()
		prevID := a.prevSessionID
		if curCwd := a.Chat.Cwd.Peek(); curCwd != "" {
			a.Composer.SetDraftCwd(curCwd)
		}
		a.prevSessionID = ""
		a.Chat.EnterNewDraft()
		a.Sidebar.ActiveSessionID.Set("")
		if prevID != "" {
			a.Composer.OnSessionSwitching(prevID, "")
		}
		a.ShowChat()
		a.Composer.FocusInput()
	}
	if a.interceptSettingsLeave(goFn) {
		return
	}
	goFn()
}

// Bind attaches the UI context to all sub-stores.
func (a *AppStore) Bind(c *ui.Context) {
	if c == nil || a.disposed.Load() {
		return
	}
	a.mu.Lock()
	a.ctx = c
	a.mu.Unlock()
	a.Chat.Bind(c)
	a.Composer.Bind(c)
	a.Sidebar.Bind(c)
	if a.Settings != nil {
		a.Settings.Bind(c)
	}
}

// Dispose tears down all sub-stores and subscriptions idempotently.
func (a *AppStore) Dispose() {
	if !a.disposed.CompareAndSwap(false, true) {
		return
	}
	a.mu.Lock()
	unsub := a.unsubSettings
	a.unsubSettings = nil
	a.ctx = nil
	a.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	if a.Settings != nil {
		a.Settings.Dispose()
	}
	a.Composer.Dispose()
	a.Sidebar.Dispose()
	a.Chat.Dispose()
}
