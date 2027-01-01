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
	"github.com/sparrow-agent/sparrow/core/schedule"
	"github.com/sparrow-agent/sparrow/core/settings"
)

// AppRunner aggregates the runner methods consumed across Sidebar, Chat, and Composer.
type AppRunner interface {
	ChatRunner
	SidebarRunner
	ComposerRunner
}

var _ AppRunner = (*runner.SessionManager)(nil)

// ActiveTerminal is a UI-thread snapshot. Stop detaches input and returns
// a completion channel independent of the window event queue.
type ActiveTerminal struct {
	Name string
	Stop func() <-chan struct{}
}

// AppStore wires together SidebarState, ChatState, and ComposerState
// for the desktop shell window.
type AppStore struct {
	Schedules       *schedule.Service
	OpenSchedule    func(string)
	ScheduleEditing func() bool
	ScheduleSaving  func() bool
	ScheduleVisible *ui.Signal[bool]
	ActiveTerminals func(session string) []ActiveTerminal
	Draining        *ui.Signal[bool]
	ForgetTerminals func(session string)

	CanBindCreated func(string) bool
	Runner         AppRunner
	Projects       SidebarProjects
	Catalog        *config.Catalog
	Sidebar        *SidebarState
	Chat           *ChatState
	Composer       *ComposerState

	unsubProjects func()
	unsubSettings func()
	mu            sync.Mutex
	ctx           *ui.Context
	disposed      atomic.Bool

	prevSessionID string
	lastConfigRev uint64
	pendingConfig *settings.ChangeEvent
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
	app := &AppStore{Draining: ui.NewSignal(false),
		Runner:   r,
		Projects: proj,
		Catalog:  catalog,
	}

	onSessionDeleted := func(sessionID string) {
		if app.ForgetTerminals != nil {
			app.ForgetTerminals(sessionID)
		}
		app.Chat.cancelOpening(sessionID)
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
			if app.Composer.sessionDirs == nil {
				app.Composer.sessionDirs = map[string]string{}
			}
			app.Composer.sessionDirs[snap.SessionID] = snap.Cwd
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

			app.Chat.OpenAndBind(summary.ID, runner.OpenOptions{})
		},
		OnStartBranchEdit: func(target *BranchEditTarget) {
			if target == nil {
				return
			}
			app.Composer.EnterBranchEdit(target.OriginalText, target.Terminal...)
		},
		OnCancelBranchEdit: func(restoreDraft bool) {
			app.Composer.ExitBranchEdit(restoreDraft)
		},
	})

	app.Composer = NewComposerStateWithConfig(r, app.Chat, appCfg, catalog)
	app.Composer.extensions = settingsSvc
	app.Composer.newDraft = app.StartNewDraft

	app.Sidebar = NewSidebarState(r, proj, SidebarOptions{
		OnNavigationStart: func() {
			app.Chat.CancelPendingOpen()
		},
		OnNewDraft: app.StartNewDraft,
		OnOpenSession: func(id string, opts runner.OpenOptions) {
			app.Chat.OpenAndBind(id, opts)
		},
		OnOpenPendingApproval: func(id, approvalID string) {
			app.Chat.ScrollToApprovalOrOpen(id, approvalID, runner.OpenOptions{})
		},
		OnSessionCreated: func(snap *runner.SessionSnapshot) {
			app.Chat.BindExisting(snap)
			app.Composer.FocusInput()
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
			if tree := runner.SelectedTree(ctx); tree != nil {
				if e := tree.Check(ctx, cwd); e != nil {
					return nil, e
				}
			} else if proj != nil {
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

			if app.CanBindCreated != nil && !app.CanBindCreated(snap.SessionID) {
				return
			}
			app.Chat.BindExisting(snap)
			if app.Chat.SessionID.Peek() == snap.SessionID {
				app.Composer.FocusInput()
			}
		},
		StatDir: statDir,
	})

	if svc, ok := proj.(*projects.Service); ok {
		app.unsubProjects = svc.Subscribe(app.Sidebar.Refresh)
	}
	if settingsSvc != nil {
		app.unsubSettings = settingsSvc.Subscribe(func(ev settings.ChangeEvent) {
			app.handleSettingsChange(ev)
		})
		if source, ok := settingsSvc.(interface {
			LatestChange() settings.ConfigSnapshot
		}); ok {
			if snap := source.LatestChange(); snap.Revision > 0 {
				app.handleSettingsChange(settings.ChangeEvent{Snapshot: snap})
			}
		}
	}

	return app
}

func (a *AppStore) handleSettingsChange(ev settings.ChangeEvent) {
	if a.disposed.Load() {
		return
	}
	a.mu.Lock()
	c := a.ctx
	if c == nil && (a.pendingConfig == nil || a.pendingConfig.Snapshot.Revision <= ev.Snapshot.Revision) {
		a.pendingConfig = &ev
	}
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
	})
}

// StartNewDraft switches to the cold-launch New Session draft view, invalidating
// any in-flight Create/Open/Fork navigation so stale callbacks cannot hijack the
// new draft, while preserving the current session's working directory as target.
func (a *AppStore) StartNewDraft() {
	if a.disposed.Load() {
		return
	}
	// Advance Sidebar.navGen AND cancel pending ChatState.OpenAndBind atomically.
	a.Sidebar.NextNavigation()
	a.Composer.draftDirEpoch++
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

	a.Composer.FocusInput()
}

// Bind attaches the UI context to all sub-stores.
func (a *AppStore) Bind(c *ui.Context) {
	if c == nil || a.disposed.Load() {
		return
	}
	a.mu.Lock()
	a.ctx = c
	pending := a.pendingConfig
	a.pendingConfig = nil
	a.mu.Unlock()
	if pending != nil {
		a.handleSettingsChange(*pending)
	}
	a.Chat.Bind(c)
	a.Composer.Bind(c)
	a.Sidebar.Bind(c)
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
	if a.unsubProjects != nil {
		a.unsubProjects()
	}
	a.Composer.Dispose()
	a.Sidebar.Dispose()
	a.Chat.Dispose()
}
