package state

import (
	"context"
	"maps"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
)

// SidebarRunner is the minimal runner interface consumed by SidebarState.
type SidebarRunner interface {
	CreateSession(ctx context.Context, opts runner.CreateOptions) (*runner.SessionSnapshot, error)
	DeleteSession(ctx context.Context, sessionID string) error
	SubscribeGlobal(fn func(runner.GlobalEvent)) func()
	ActiveStatuses() map[string]runner.SessionStatus
}

// SidebarProjects is the minimal projects service interface consumed by SidebarState.
type SidebarProjects interface {
	List(ctx context.Context) ([]projects.ProjectView, error)
	RegisterProject(cwd string) error
	ForkToNewCwd(sessionID, targetCwd, title string) (*session.Summary, error)
}

var (
	_ SidebarRunner   = (*runner.SessionManager)(nil)
	_ SidebarProjects = (*projects.Service)(nil)
)

// MissingCwdPrompt holds information displayed when opening a session whose
// recorded working directory no longer exists.
type MissingCwdPrompt struct {
	SessionID   string
	OriginalCwd string
	Title       string
}

// SidebarOptions configures SidebarState callbacks.
type SidebarOptions struct {
	OnNavigationStart         func()
	OnOpenSession             func(id string, opts runner.OpenOptions)
	OnSessionCreated          func(snap *runner.SessionSnapshot)
	OnSessionDeleted          func(sessionID string)
	OnGroupsLoaded            func(groups []projects.ProjectView)
	ResolveNewSessionDefaults func() (ModelSelection, bool)
}

// SidebarState manages project-grouped session listing, search filtering,
// live status badges, deletion confirmation, and missing-cwd recovery.
type SidebarState struct {
	Groups          *ui.Signal[[]projects.ProjectView]
	SearchQuery     *ui.Signal[string]
	FilteredGroups  ui.Reader[[]projects.ProjectView]
	ActiveSessionID *ui.Signal[string]
	Statuses        *ui.Signal[map[string]runner.SessionStatus]
	CollapsedCwds   map[string]*ui.Signal[bool]
	MissingCwdModal *ui.Signal[*MissingCwdPrompt]
	DeleteTarget    *ui.Signal[*session.Summary]
	Loading         *ui.Signal[bool]
	ErrorMsg        *ui.Signal[string]

	runner   SidebarRunner
	projects SidebarProjects
	opts     SidebarOptions

	baseCtx    context.Context
	baseCancel context.CancelFunc
	disposed   atomic.Bool

	mu             sync.Mutex
	ctx            *ui.Context
	globalUnsub    func()
	refreshRunning bool
	refreshDirty   bool
	navGen         uint64
}

// NewSidebarState creates a SidebarState bound to r and proj.
func NewSidebarState(r SidebarRunner, proj SidebarProjects, opts SidebarOptions) *SidebarState {
	groups := ui.NewSignalFunc([]projects.ProjectView(nil), nil)
	query := ui.NewSignal("")
	filtered := ui.NewMemoFunc(func() []projects.ProjectView {
		return projects.Search(groups.Get(), query.Get())
	}, nil)
	baseCtx, baseCancel := context.WithCancel(context.Background())

	initialStatuses := map[string]runner.SessionStatus{}
	if r != nil {
		if active := r.ActiveStatuses(); len(active) > 0 {
			initialStatuses = maps.Clone(active)
		}
	}

	return &SidebarState{
		Groups:          groups,
		SearchQuery:     query,
		FilteredGroups:  filtered,
		ActiveSessionID: ui.NewSignal(""),
		Statuses:        ui.NewSignalFunc(initialStatuses, nil),
		CollapsedCwds:   make(map[string]*ui.Signal[bool]),
		MissingCwdModal: ui.NewSignal[*MissingCwdPrompt](nil),
		DeleteTarget:    ui.NewSignal[*session.Summary](nil),
		Loading:         ui.NewSignal(false),
		ErrorMsg:        ui.NewSignal(""),
		runner:          r,
		projects:        proj,
		opts:            opts,
		baseCtx:         baseCtx,
		baseCancel:      baseCancel,
	}
}

// CollapsedSignal returns the per-project collapse state Signal (UI thread only).
func (s *SidebarState) CollapsedSignal(cwd string) *ui.Signal[bool] {
	sig, ok := s.CollapsedCwds[cwd]
	if !ok {
		sig = ui.NewSignal(false)
		s.CollapsedCwds[cwd] = sig
	}
	return sig
}

// Bind records the UI context, subscribes once to global runner events,
// seeds active statuses, and triggers an initial list refresh.
func (s *SidebarState) Bind(c *ui.Context) {
	if c == nil || s.disposed.Load() {
		return
	}
	s.mu.Lock()
	s.ctx = c
	shouldSub := s.globalUnsub == nil && s.runner != nil
	s.mu.Unlock()

	if shouldSub {
		unsub := s.runner.SubscribeGlobal(s.handleGlobalEvent)
		s.mu.Lock()
		if s.disposed.Load() || s.globalUnsub != nil {
			s.mu.Unlock()
			if unsub != nil {
				unsub()
			}
			return
		}
		s.globalUnsub = unsub
		s.mu.Unlock()
		s.Refresh()
	}
}

// Dispose cancels pending operations, unsubscribes from global runner events,
// and drops late UI callbacks. Idempotent.
func (s *SidebarState) Dispose() {
	if !s.disposed.CompareAndSwap(false, true) {
		return
	}
	s.baseCancel()

	s.mu.Lock()
	unsub := s.globalUnsub
	s.globalUnsub = nil
	s.ctx = nil
	s.mu.Unlock()

	if unsub != nil {
		unsub()
	}
}

func (s *SidebarState) handleGlobalEvent(ev runner.GlobalEvent) {
	if s.disposed.Load() {
		return
	}
	if ev.Status != nil {
		sid := ev.SessionID
		st := *ev.Status
		s.postUI(func() {
			next := maps.Clone(s.Statuses.Peek())
			if next == nil {
				next = make(map[string]runner.SessionStatus, 1)
			}
			next[sid] = st
			s.Statuses.Set(next)
		})
	}
	if ev.ListDirty {
		s.Refresh()
	}
}

// Refresh fetches project-grouped sessions on a background goroutine with
// single-flight coalescing so rapid ListDirty bursts never apply out of order.
func (s *SidebarState) Refresh() {
	if s.disposed.Load() || s.projects == nil {
		return
	}
	s.mu.Lock()
	if s.refreshRunning {
		s.refreshDirty = true
		s.mu.Unlock()
		return
	}
	s.refreshRunning = true
	s.refreshDirty = false
	s.mu.Unlock()

	s.postUI(func() { s.Loading.Set(true) })

	go func() {
		for {
			if s.disposed.Load() {
				s.finishRefresh()
				return
			}
			groups, err := s.projects.List(s.baseCtx)
			if s.disposed.Load() {
				s.finishRefresh()
				return
			}
			if err != nil {
				errMsg := err.Error()
				s.postUI(func() {
					s.ErrorMsg.Set("加载项目列表失败：" + errMsg)
				})
			} else {
				s.postUI(func() {
					s.Groups.Set(groups)
					if strings.HasPrefix(s.ErrorMsg.Peek(), "加载项目列表失败：") {
						s.ErrorMsg.Set("")
					}
					if s.opts.OnGroupsLoaded != nil {
						s.opts.OnGroupsLoaded(groups)
					}
				})
			}

			s.mu.Lock()
			if s.refreshDirty && !s.disposed.Load() {
				s.refreshDirty = false
				s.mu.Unlock()
				continue
			}
			s.refreshRunning = false
			s.mu.Unlock()
			s.postUI(func() { s.Loading.Set(false) })
			return
		}
	}()
}

func (s *SidebarState) finishRefresh() {
	s.mu.Lock()
	s.refreshRunning = false
	s.refreshDirty = false
	s.mu.Unlock()
}

// NextNavigation advances the navigation generation and cancels any in-flight
// OpenAndBind call so concurrent draft-create/open/fork flows cannot clobber
// a newer user intent.
func (s *SidebarState) NextNavigation() uint64 {
	gen := s.nextNavGen()
	if s.opts.OnNavigationStart != nil {
		s.opts.OnNavigationStart()
	}
	return gen
}

// IsLatestNavigation reports whether gen is still the latest navigation intent.
func (s *SidebarState) IsLatestNavigation(gen uint64) bool {
	return s.isLatestNav(gen)
}

func (s *SidebarState) nextNavGen() uint64 {
	s.mu.Lock()
	s.navGen++
	gen := s.navGen
	s.mu.Unlock()
	return gen
}

func (s *SidebarState) isLatestNav(gen uint64) bool {
	s.mu.Lock()
	ok := s.navGen == gen
	s.mu.Unlock()
	return ok
}

// NewSessionInCwd registers cwd (if needed), creates a new session with the
// default model/provider/thinking selection, refreshes the list, and activates
// it if no newer navigation intent superseded it.
func (s *SidebarState) NewSessionInCwd(cwd string) {
	if s.disposed.Load() || s.runner == nil {
		return
	}
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return
	}
	var sel ModelSelection
	ok := false
	if s.opts.ResolveNewSessionDefaults != nil {
		sel, ok = s.opts.ResolveNewSessionDefaults()
	}
	if !ok || strings.TrimSpace(sel.ID) == "" {
		msg := "请先配置默认模型后再新建会话"
		s.ErrorMsg.Set(msg)
		if c := s.uiContext(); c != nil {
			c.Toast(msg)
		}
		return
	}
	s.ErrorMsg.Set("")
	myGen := s.nextNavGen()
	if s.opts.OnNavigationStart != nil {
		s.opts.OnNavigationStart()
	}

	go func() {
		if s.projects != nil {
			if err := s.projects.RegisterProject(trimmed); err != nil {
				errMsg := err.Error()
				s.postUI(func() {
					s.ErrorMsg.Set("登记项目目录失败：" + errMsg)
					if c := s.uiContext(); c != nil {
						c.Toast("登记项目目录失败：" + errMsg)
					}
				})
				return
			}
		}
		snap, err := s.runner.CreateSession(s.baseCtx, runner.CreateOptions{
			Cwd:           trimmed,
			Model:         sel.ID,
			Provider:      sel.Provider,
			ThinkingLevel: sel.ThinkingLevel,
		})
		if err != nil {
			errMsg := err.Error()
			s.postUI(func() {
				s.ErrorMsg.Set("新建会话失败：" + errMsg)
				if c := s.uiContext(); c != nil {
					c.Toast("新建会话失败：" + errMsg)
				}
			})
			return
		}
		s.Refresh()
		s.postUI(func() {
			if !s.isLatestNav(myGen) {
				return
			}
			if strings.HasPrefix(s.ErrorMsg.Peek(), "新建会话失败：") {
				s.ErrorMsg.Set("")
			}
			if s.opts.OnSessionCreated != nil {
				s.opts.OnSessionCreated(snap)
			}
		})
	}()
}

// OpenSession delegates opening session id to the wired callback.
func (s *SidebarState) OpenSession(id string) {
	if s.disposed.Load() || strings.TrimSpace(id) == "" {
		return
	}
	s.nextNavGen()
	if s.opts.OnOpenSession != nil {
		s.opts.OnOpenSession(id, runner.OpenOptions{})
	}
}

// ShowMissingCwd opens the missing-directory modal for sessionID.
func (s *SidebarState) ShowMissingCwd(sessionID string, err *session.MissingCwdError) {
	if s.disposed.Load() || err == nil {
		return
	}
	title := s.lookupTitle(sessionID)
	s.MissingCwdModal.Set(&MissingCwdPrompt{
		SessionID:   sessionID,
		OriginalCwd: err.OriginalCwd,
		Title:       title,
	})
}

// ContinueMissingCwd reopens the missing-cwd session using the user's home
// directory as fallback without altering Header.Cwd.
func (s *SidebarState) ContinueMissingCwd() {
	prompt := s.MissingCwdModal.Peek()
	if prompt == nil || s.disposed.Load() {
		return
	}
	s.MissingCwdModal.Set(nil)
	s.nextNavGen()
	fallback, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(fallback) == "" {
		fallback = "."
	}
	if s.opts.OnOpenSession != nil {
		s.opts.OnOpenSession(prompt.SessionID, runner.OpenOptions{
			MissingCwdPolicy: session.MissingCwdContinue,
			FallbackCwd:      fallback,
		})
	}
}

// ForkMissingCwd forks the missing-cwd session into newCwd on a background
// goroutine, refreshes the list, and opens the newly forked session if no
// newer navigation intent superseded it.
func (s *SidebarState) ForkMissingCwd(newCwd string) {
	prompt := s.MissingCwdModal.Peek()
	trimmed := strings.TrimSpace(newCwd)
	if prompt == nil || trimmed == "" || s.disposed.Load() || s.projects == nil {
		return
	}
	s.MissingCwdModal.Set(nil)
	myGen := s.nextNavGen()
	if s.opts.OnNavigationStart != nil {
		s.opts.OnNavigationStart()
	}

	go func() {
		summary, err := s.projects.ForkToNewCwd(prompt.SessionID, trimmed, "")
		if err != nil {
			errMsg := err.Error()
			s.postUI(func() {
				s.ErrorMsg.Set("Fork 会话失败：" + errMsg)
				if c := s.uiContext(); c != nil {
					c.Toast("Fork 会话失败：" + errMsg)
				}
			})
			return
		}
		s.Refresh()
		if summary != nil {
			s.postUI(func() {
				if !s.isLatestNav(myGen) {
					return
				}
				if strings.HasPrefix(s.ErrorMsg.Peek(), "Fork 会话失败：") {
					s.ErrorMsg.Set("")
				}
				if s.opts.OnOpenSession != nil {
					s.opts.OnOpenSession(summary.ID, runner.OpenOptions{})
				}
			})
		}
	}()
}

// IsSessionBusy reactively reports whether sessionID is running, awaiting
// approval, or compacting.
func (s *SidebarState) IsSessionBusy(sessionID string) bool {
	st, ok := s.Statuses.Get()[sessionID]
	if !ok {
		return false
	}
	return isBusyRunState(st.State)
}

// IsSessionBusyPeek checks whether sessionID is busy without subscribing.
func (s *SidebarState) IsSessionBusyPeek(sessionID string) bool {
	st, ok := s.Statuses.Peek()[sessionID]
	if !ok {
		return false
	}
	return isBusyRunState(st.State)
}

func isBusyRunState(st runner.RunState) bool {
	return st == runner.StateRunning ||
		st == runner.StateAwaitingApproval ||
		st == runner.StateCompacting
}

// ConfirmDelete deletes summary after checking that the session is idle.
func (s *SidebarState) ConfirmDelete(summary *session.Summary) {
	s.DeleteTarget.Set(nil)
	if summary == nil || s.disposed.Load() || s.runner == nil {
		return
	}
	if s.IsSessionBusyPeek(summary.ID) {
		if c := s.uiContext(); c != nil {
			c.Toast("请先中止当前运行")
		}
		return
	}
	sid := summary.ID
	go func() {
		if err := s.runner.DeleteSession(s.baseCtx, sid); err != nil {
			errMsg := err.Error()
			s.postUI(func() {
				s.ErrorMsg.Set("删除会话失败：" + errMsg)
				if c := s.uiContext(); c != nil {
					c.Toast("删除会话失败：" + errMsg)
				}
			})
			return
		}
		s.Refresh()
		s.postUI(func() {
			if strings.HasPrefix(s.ErrorMsg.Peek(), "删除会话失败：") {
				s.ErrorMsg.Set("")
			}
			if s.opts.OnSessionDeleted != nil {
				s.opts.OnSessionDeleted(sid)
			}
		})
	}()
}

func (s *SidebarState) lookupTitle(sessionID string) string {
	for _, g := range s.Groups.Peek() {
		for _, sess := range g.Sessions {
			if sess.ID == sessionID {
				return sess.Title
			}
		}
	}
	return ""
}

func (s *SidebarState) uiContext() *ui.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctx
}

func (s *SidebarState) postUI(fn func()) {
	if s.disposed.Load() || fn == nil {
		return
	}
	s.mu.Lock()
	c := s.ctx
	s.mu.Unlock()
	if c == nil {
		return
	}
	c.Post(func() {
		if s.disposed.Load() {
			return
		}
		fn()
	})
}
