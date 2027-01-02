// Package runner manages the lifecycle, concurrency, tool approvals,
// optimistic external-modification detection, and idle memory reclamation of
// active agent sessions across multiple projects.
package runner

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/compose"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/timeline"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

const (
	// DefaultIdleTTL is the default inactivity duration before an idle session
	// handle is evicted from memory while keeping its persisted JSONL intact.
	DefaultIdleTTL = 15 * time.Minute
	// DefaultReapInterval is the default interval between idle TTL sweeps.
	DefaultReapInterval = 1 * time.Minute
)

var (
	// ErrSessionNotOpen indicates the requested session is not currently loaded in memory.
	ErrSessionNotOpen = errors.New("runner: session not open")
	// ErrApprovalNotFound indicates the approval ID is unknown, already resolved, or canceled.
	ErrApprovalNotFound = errors.New("runner: approval request not found or already resolved")
	// ErrExternalConflict indicates the session was modified externally (e.g. via CLI)
	// since this manager last synchronized with the session store.
	ErrExternalConflict = errors.New("runner: session was modified externally")
)

// RunState describes the macro lifecycle state of a managed session.
type RunState string

const (
	// StateIdle indicates no run or compaction is active.
	StateIdle RunState = "idle"
	// StateRunning indicates an agent run is actively executing.
	StateRunning RunState = "running"
	// StateAwaitingApproval indicates a run is blocked waiting for a tool approval decision.
	StateAwaitingApproval RunState = "awaiting_approval"
	// StateCompacting indicates manual context compaction is currently running.
	StateCompacting RunState = "compacting"
)

// SessionStatus is the lightweight status summary consumed by sidebar rows and
// global state subscribers.
type SessionStatus struct {
	HasReminders    bool
	ReminderWarning string
	// OperationID identifies the active run or manual compaction across handle rebuilds.
	OperationID      uint64
	SessionID        string
	State            RunState
	PendingApprovals int
	HasConflict      bool
	Model            string
	Provider         string
	ThinkingLevel    string
	LastError        string
}

// ImageInput carries raw image bytes and MIME type to attach to a user message.
type ImageInput = compose.Image

// SendRequest is resolved once, against the actual session working directory.
type SendRequest = compose.Input

// CreateOptions configures SessionManager.CreateSession.
type CreateOptions struct {
	// ExpectedRoot requires exact provider, model and directory for scheduled creation.
	ExpectedRoot  *workspace.Root
	Cwd           string
	Model         string
	Provider      string
	ThinkingLevel string
	Title         string
}

// OpenOptions configures SessionManager.OpenSession.
type OpenOptions struct {
	Expected         *gitx.TreeTarget
	MissingCwdPolicy session.MissingCwdPolicy
	FallbackCwd      string
}

// SessionSnapshot is a read-only point-in-time view returned by Create, Open,
// Snapshot, and Reload operations.
type SessionSnapshot struct {
	CwdInfo       os.FileInfo // Directory identity at session creation or open.
	SessionID     string
	Title         string
	Cwd           string
	Model         string
	Provider      string
	ThinkingLevel string
	// Epoch is the monotonic handle epoch assigned when this session handle is
	// published; it advances across ReloadSession and reaper re-opens.
	Epoch uint64
	// Seq is the monotonic per-handle event sequence included in this snapshot.
	Seq      uint64
	LeafID   string
	Tree     timeline.TreeSnapshot
	Status   SessionStatus
	Timeline timeline.Snapshot
}

// SessionEventKind discriminates events emitted on per-session subscriptions.
type SessionEventKind string

const (
	// SessionEventPatch carries an incremental timeline.Patch.
	SessionEventPatch SessionEventKind = "patch"
	// SessionEventStatus carries an updated SessionStatus.
	SessionEventStatus SessionEventKind = "status"
	// SessionEventConflict notifies listeners of an external modification conflict.
	SessionEventConflict SessionEventKind = "conflict"
	// SessionEventReloaded carries a freshly reloaded SessionSnapshot.
	SessionEventReloaded SessionEventKind = "reloaded"
	// SessionEventTreeUpdated carries updated EntryID bindings and tree topology
	// after persistence settles, without replacing rendered TimelineRow objects.
	SessionEventTreeUpdated SessionEventKind = "tree_updated"
	// SessionEventDeleted notifies listeners that the session was deleted.
	SessionEventDeleted SessionEventKind = "deleted"
)

// TreeUpdate carries updated persisted entry bindings and tree topology for a
// session after a run settles.
type TreeUpdate struct {
	LeafID    string
	Tree      timeline.TreeSnapshot
	EntryByID map[string]timeline.EntryBinding
}

// SessionEvent is delivered to subscribers registered via Subscribe.
type SessionEvent struct {
	SessionID string
	// Epoch identifies the managed session handle that produced this event.
	Epoch uint64
	// Seq is the monotonic per-handle sequence number assigned when enqueued
	// (0 for unsequenced events such as SessionEventDeleted).
	Seq      uint64
	Kind     SessionEventKind
	Patch    *timeline.Patch
	Status   *SessionStatus
	Snapshot *SessionSnapshot // populated when Kind == SessionEventReloaded
	Tree     *TreeUpdate      // populated when Kind == SessionEventTreeUpdated
	Message  string           // populated when Kind == SessionEventConflict
}

// GlobalEvent notifies sidebar and app-level observers about status changes or
// list mutations across all sessions.
type GlobalEvent struct {
	RunID                 uint64
	Outcome               RunOutcome
	ApprovalID            string
	ApprovalOrder         uint64
	Deleted               bool
	SessionID             string
	Status                *SessionStatus
	ListDirty             bool
	DirectoryTrustChanged bool // SDK confirmed a persisted directory approval.
}

// Options configures SessionManager.
type Options struct {
	ReviewDir    string
	Extensions   compose.Extensions
	SessionStore session.Store
	ConfigStore  *config.Store
	Catalog      *config.Catalog
	Credentials  *config.CredentialManager
	TrustManager *trust.Manager
	IdleTTL      time.Duration
	ReapInterval time.Duration
	Clock        func() time.Time

	// Optional factories for tests; when nil, agent.New / agent.Resume are used.
	NewSessionFunc    func(opts ...agent.Option) (*agent.Session, error)
	ResumeSessionFunc func(ctx context.Context, store session.Store, id string, opts ...agent.Option) (*agent.Session, error)
}

// sessionHandle is the internal seam implemented by *agent.Session and test fakes.
type sessionHandle interface {
	NextReminderFire() time.Time
	ClaimDueReminders(time.Time) []string
	ID() string
	WorkingDir() string
	Model() string
	Provider() string
	ThinkingLevel() string
	LeafID() string
	StreamContent(ctx context.Context, parts []agent.ContentPart, onEvent func(agent.Event)) (string, error)
	SteerContent(ctx context.Context, parts []agent.ContentPart) error
	FollowUpContent(ctx context.Context, parts []agent.ContentPart) error
	Abort()
	SetModel(model string, opts ...agent.SetModelOption) error
	SetThinkingLevel(level string) error
	SwitchLeaf(ctx context.Context, entryID string, opts ...agent.SwitchLeafOption) error
	Compact(ctx context.Context, opts ...agent.CompactOption) (*agent.CompactionResult, error)
	Subscribe(fn func(agent.Event)) (unsubscribe func())
	Close() error
}

type treeKey struct{}

// WithTreeTarget pins the first creation and submission to a user selection.
func WithTreeTarget(ctx context.Context, t *gitx.TreeTarget) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, treeKey{}, t)
}
func SelectedTree(ctx context.Context) *gitx.TreeTarget {
	t, _ := ctx.Value(treeKey{}).(*gitx.TreeTarget)
	return t
}
