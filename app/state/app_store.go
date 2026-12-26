package state

import (
	"context"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// AppRunner aggregates the runner methods consumed across Sidebar, Chat, and Composer.
type AppRunner interface {
	ChatRunner
	SidebarRunner
	ComposerRunner
}

var _ AppRunner = (*runner.SessionManager)(nil)

// AppStore wires together SidebarState, ChatState, and ComposerState for the
// desktop shell window.
type AppStore struct {
	Runner   AppRunner
	Projects SidebarProjects
	Catalog  *config.Catalog
	Sidebar  *SidebarState
	Chat     *ChatState
	Composer *ComposerState

	prevSessionID string
}

// NewAppStore constructs and cross-wires the application-level reactive stores
// using catalog defaults.
func NewAppStore(r AppRunner, proj SidebarProjects, catalog *config.Catalog) *AppStore {
	return NewAppStoreWithConfig(r, proj, config.Config{}, catalog)
}

// NewAppStoreWithConfig constructs and cross-wires the application-level
// reactive stores, restricting the model picker to appCfg.Models (matching
// CLI /model) and seeding defaults from appCfg when configured.
func NewAppStoreWithConfig(r AppRunner, proj SidebarProjects, appCfg config.Config, catalog *config.Catalog) *AppStore {
	app := &AppStore{
		Runner:   r,
		Projects: proj,
		Catalog:  catalog,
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
			app.Chat.OpenAndBind(summary.ID, runner.OpenOptions{})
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
		OnOpenSession: func(id string, opts runner.OpenOptions) {
			app.Chat.OpenAndBind(id, opts)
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
	})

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
			app.Chat.BindExisting(snap)
			app.Composer.FocusInput()
		},
	})

	return app
}

// Bind attaches the UI context to all sub-stores.
func (a *AppStore) Bind(c *ui.Context) {
	if c == nil {
		return
	}
	a.Chat.Bind(c)
	a.Composer.Bind(c)
	a.Sidebar.Bind(c)
}

// Dispose tears down all sub-stores idempotently.
func (a *AppStore) Dispose() {
	a.Composer.Dispose()
	a.Sidebar.Dispose()
	a.Chat.Dispose()
}
