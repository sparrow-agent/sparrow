package state

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/core/compose"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

const (
	// MaxImageAttachments caps the number of pending image attachments per draft.
	MaxImageAttachments = compose.MaxImages
	// MaxImageBytes caps each compressed image attachment size at 20 MiB.
	MaxImageBytes = compose.MaxBytes
	// MaxImageDimension caps either image side before full raster decoding.
	MaxImageDimension = compose.MaxDimension
	// MaxImagePixels caps total raster pixel count (16 Mi pixels ~= 64 MiB RGBA)
	// before decoding to defend against compressed image bombs.
	MaxImagePixels = compose.MaxPixels
	// ThumbnailMaxSide bounds the decoded UI preview bitmap side length (2x for 56 DIP).
	ThumbnailMaxSide = 112

	maxConcurrentDecodes = 2
)

// ThinkingLevels lists the supported reasoning effort levels in selector order.
var ThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

var supportedImageExts = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
}

var decodedFormatMIME = map[string]string{
	"png":  "image/png",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
}

// ModelSelection carries the full provider-qualified model identity selected by the user.
type ModelSelection struct {
	ID            string
	Provider      string
	ThinkingLevel string
}

// ComposerRunner is the minimal runner interface consumed by ComposerState.
type ComposerRunner interface {
	Send(ctx context.Context, sessionID string, req runner.SendRequest) error
	Steer(ctx context.Context, sessionID string, req runner.SendRequest) error
	FollowUp(ctx context.Context, sessionID string, req runner.SendRequest) error
	Abort(sessionID string) error
	SetModel(ctx context.Context, sessionID, model string, opts ...agent.SetModelOption) error
	SetThinkingLevel(ctx context.Context, sessionID, level string) error
	Compact(ctx context.Context, sessionID, instructions string) (*agent.CompactionResult, error)
}

var _ ComposerRunner = (*runner.SessionManager)(nil)

// ImageAttachment holds raw bytes and bounded thumbnail preview metadata for a draft attachment.
type ImageAttachment struct {
	ID        string
	Name      string
	MIMEType  string
	Bytes     []byte
	SizeBytes int
	Preview   ui.ImageSource
}

// DraftSessionLauncher bridges cold-launch draft-mode submission to
// session creation and navigation generation tracking.
type DraftSessionLauncher struct {
	BeginNavigation    func() uint64
	IsLatestNavigation func(gen uint64) bool
	CreateSession      func(ctx context.Context, cwd string, sel ModelSelection) (*runner.SessionSnapshot, error)
	OnSessionReady     func(snap *runner.SessionSnapshot, navGen uint64)
	RefreshList        func()
	// StatDir optionally verifies that a draft working directory exists on disk.
	// When nil, only empty or $HOME-fallback directories prompt confirmation.
	StatDir func(dir string) bool
}

// decodeTarget identifies the draft/session slot that initiated an attachment
// decode or slot reservation so callbacks can follow cold-launch migration.
type decodeTarget struct {
	sessionID string
	coldEpoch uint64
}

// DraftDirConfirmPrompt asks the user to confirm the target directory before
// creating a new session when DraftCwd is missing or fell back to $HOME.
type DraftDirConfirmPrompt struct {
	TargetDir  string
	Reason     string
	IsFallback bool
}

// ComposerState manages draft text, image attachments, per-session draft
// persistence, serialized model/thinking hot-switching, compact, abort, and send actions.
type ComposerState struct {
	ReminderOverlayOpen    func() bool
	TerminalBlocks         *ui.Signal[[]*compose.TerminalBlock]
	terminalBySession      map[string][]*compose.TerminalBlock
	stashedTerminal        []*compose.TerminalBlock
	CommandDialog          *ui.Signal[*CommandDialog]
	CompletionRevision     *ui.Signal[uint64]
	extensions             compose.Extensions
	index                  compose.Index
	newDraft               func()
	draftCommands          map[string]compose.Candidate
	Draft                  *ui.Signal[string]
	DraftCwd               *ui.Signal[string]
	DraftCwdIsFallback     *ui.Signal[bool]
	PendingDraftDirConfirm *ui.Signal[*DraftDirConfirmPrompt]
	Attachments            *ui.Signal[[]*ImageAttachment]
	AvailableModels        *ui.Signal[[]config.ModelEntry]
	ModelOptionLabels      ui.Reader[[]string]
	SelectedModel          *ui.Signal[string]
	SelectedThinking       *ui.Signal[string]
	Submitting             *ui.Signal[bool]
	ConfigPending          *ui.Signal[bool]
	ErrorMsg               *ui.Signal[string]

	runner          ComposerRunner
	chat            *ChatState
	catalog         *config.Catalog
	draftLauncher   *DraftSessionLauncher
	defaultEntry    config.ModelEntry
	hasDefault      bool
	defaultThinking string

	baseCtx    context.Context
	baseCancel context.CancelFunc
	disposed   atomic.Bool
	nextAttID  atomic.Uint64
	decodeSem  chan struct{}

	mu            sync.Mutex
	ctx           *ui.Context
	focusFn       func()
	inputState    func() (focused, composing bool)
	labelMap      map[string]config.ModelEntry
	decodeThumbFn func(raw []byte, maxSide int) (ui.ImageSource, error)

	// UI-thread only state.
	sessionDirs            map[string]string
	currentSessionID       string
	coldDraftEpoch         uint64
	draftDirEpoch          uint64
	DraftExplicit          bool
	DraftTree              *TreeTarget
	TreePending            bool
	confirmProject         bool
	migratedDrafts         map[uint64]string
	draftsBySession        map[string]string
	attachmentsBySession   map[string][]*ImageAttachment
	submittingBySession    map[string]bool
	configPendingBySession map[string]bool
	configGenBySession     map[string]uint64
	reservedSlotsBySession map[string]int
	deletedSessions        map[string]bool

	hasBranchStash     bool
	stashedCommand     compose.Candidate
	editOpGen          uint64
	stashedDraft       string
	stashedAttachments []*ImageAttachment
}

// ResolveConfiguredModels returns the curated model list matching CLI /model:
// when appCfg.Models is non-empty, only user-configured entries are returned
// (enriched with unset metadata from catalog), plus appCfg.Model if missing;
// otherwise it falls back to the full catalog.
func ResolveConfiguredModels(appCfg config.Config, catalog *config.Catalog) (entries []config.ModelEntry, defaultEntry config.ModelEntry, hasDefault bool, defaultThinking string) {
	defID := strings.TrimSpace(appCfg.DefaultModelID())
	defProv := strings.TrimSpace(appCfg.Provider)

	enrich := func(e config.ModelEntry) config.ModelEntry {
		e.ID = strings.TrimSpace(e.ID)
		e.Label = strings.TrimSpace(e.Label)
		e.Provider = strings.TrimSpace(e.Provider)
		e.BaseURL = strings.TrimSpace(e.BaseURL)
		e.Protocol = strings.TrimSpace(e.Protocol)
		e.Credential = strings.TrimSpace(e.Credential)
		e.ThinkingLevel = strings.TrimSpace(e.ThinkingLevel)
		if catalog == nil {
			return e
		}
		lookupProv := e.Provider
		if lookupProv == "" && e.BaseURL != "" {
			return e
		}
		meta, ok := catalog.Lookup(lookupProv, e.ID)
		if !ok {
			return e
		}
		if e.Provider == "" && e.BaseURL == "" {
			e.Provider = meta.Provider
		}
		if !e.ContextWindow.Set && meta.ContextWindow.Set {
			e.ContextWindow = meta.ContextWindow
		}
		if e.ImageLimits == nil && meta.ImageLimits != nil {
			cp := *meta.ImageLimits
			e.ImageLimits = &cp
		}
		if e.Compaction == nil && meta.Compaction != nil {
			cp := *meta.Compaction
			e.Compaction = &cp
		}
		if len(e.SamplingParamsByThinkingLevel) == 0 && len(meta.SamplingParamsByThinkingLevel) > 0 {
			e.SamplingParamsByThinkingLevel = make(map[string]config.SamplingParams, len(meta.SamplingParamsByThinkingLevel))
			for k, v := range meta.SamplingParamsByThinkingLevel {
				e.SamplingParamsByThinkingLevel[k] = v
			}
		}
		return e
	}

	containsEntry := func(list []config.ModelEntry, provider, id string) bool {
		for _, e := range list {
			if e.ID == id && (provider == "" || e.Provider == provider) {
				return true
			}
		}
		return false
	}

	if len(appCfg.Models) > 0 {
		entries = make([]config.ModelEntry, 0, len(appCfg.Models))
		for _, m := range appCfg.Models {
			if strings.TrimSpace(m.ID) == "" {
				continue
			}
			entries = append(entries, enrich(m))
		}
		if topModel := strings.TrimSpace(appCfg.Model); topModel != "" && !containsEntry(entries, defProv, topModel) {
			var extra config.ModelEntry
			if catalog != nil {
				if meta, ok := catalog.Lookup(defProv, topModel); ok {
					extra = meta
				}
			}
			if extra.ID == "" {
				extra = config.ModelEntry{ID: topModel, Provider: defProv}
			}
			entries = append([]config.ModelEntry{extra}, entries...)
		}
	} else if catalog != nil {
		entries = catalog.List(config.ModelFilter{})
		if topModel := strings.TrimSpace(appCfg.Model); topModel != "" && !containsEntry(entries, defProv, topModel) {
			extra := config.ModelEntry{ID: topModel, Provider: defProv}
			entries = append([]config.ModelEntry{extra}, entries...)
		}
	} else if topModel := strings.TrimSpace(appCfg.Model); topModel != "" {
		entries = []config.ModelEntry{{ID: topModel, Provider: defProv}}
	}

	if defID != "" {
		if defProv != "" {
			for _, e := range entries {
				if e.ID == defID && e.Provider == defProv {
					defaultEntry = e
					hasDefault = true
					break
				}
			}
		}
		if !hasDefault {
			for _, e := range entries {
				if e.ID == defID {
					defaultEntry = e
					hasDefault = true
					break
				}
			}
		}
	}
	if !hasDefault && len(appCfg.Models) == 0 && catalog != nil {
		if def, ok := catalog.Default(); ok {
			defaultEntry = def
			hasDefault = true
		}
	}
	if !hasDefault && len(entries) > 0 {
		defaultEntry = entries[0]
		hasDefault = true
	}

	defaultThinking = strings.TrimSpace(defaultEntry.ThinkingLevel)
	if defaultThinking == "" {
		defaultThinking = strings.TrimSpace(appCfg.ThinkingLevel)
	}
	if defaultThinking == "" {
		defaultThinking = "off"
	}
	return entries, defaultEntry, hasDefault, defaultThinking
}

// NewComposerState creates a ComposerState bound to r, chat, and catalog.
func NewComposerState(r ComposerRunner, chat *ChatState, catalog *config.Catalog) *ComposerState {
	return NewComposerStateWithConfig(r, chat, config.Config{}, catalog)
}

// NewComposerStateWithConfig creates a ComposerState whose available model list
// and defaults follow appCfg (matching CLI /model when appCfg.Models is set).
func NewComposerStateWithConfig(r ComposerRunner, chat *ChatState, appCfg config.Config, catalog *config.Catalog) *ComposerState {
	entries, defaultEntry, hasDefault, defaultThinking := ResolveConfiguredModels(appCfg, catalog)
	labelMap, labels := buildModelLabelIndex(entries)

	avail := ui.NewSignalFunc(entries, nil)
	initialModel := ""
	if hasDefault {
		initialModel = findLabelForEntry(entries, labels, defaultEntry.Provider, defaultEntry.ID)
	} else if len(labels) > 0 {
		initialModel = labels[0]
	}
	selectedModel := ui.NewSignal(initialModel)

	selectedThinking := ui.NewSignal(defaultThinking)
	modelOptionLabels := ui.NewMemoFunc(func() []string {
		curEntries := avail.Get()
		_, opts := buildModelLabelIndex(curEntries)
		sel := strings.TrimSpace(selectedModel.Get())
		if sel != "" && !slices.Contains(opts, sel) {
			opts = append(opts, sel)
		}
		return opts
	}, func(a, b []string) bool {
		return slices.Equal(a, b)
	})

	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &ComposerState{
		CommandDialog:          ui.NewSignal[*CommandDialog](nil),
		CompletionRevision:     ui.NewSignal[uint64](0),
		draftCommands:          make(map[string]compose.Candidate),
		Draft:                  ui.NewSignal(""),
		DraftCwd:               ui.NewSignal(""),
		DraftCwdIsFallback:     ui.NewSignal(false),
		PendingDraftDirConfirm: ui.NewSignal[*DraftDirConfirmPrompt](nil),
		TerminalBlocks:         ui.NewSignalFunc([]*compose.TerminalBlock(nil), nil),
		terminalBySession:      make(map[string][]*compose.TerminalBlock),
		Attachments:            ui.NewSignalFunc([]*ImageAttachment(nil), nil),
		AvailableModels:        avail,
		ModelOptionLabels:      modelOptionLabels,
		SelectedModel:          selectedModel,
		SelectedThinking:       selectedThinking,
		Submitting:             ui.NewSignal(false),
		ConfigPending:          ui.NewSignal(false),
		ErrorMsg:               ui.NewSignal(""),
		runner:                 r,
		chat:                   chat,
		catalog:                catalog,
		defaultEntry:           defaultEntry,
		hasDefault:             hasDefault,
		defaultThinking:        defaultThinking,
		baseCtx:                baseCtx,
		baseCancel:             baseCancel,
		decodeSem:              make(chan struct{}, maxConcurrentDecodes),
		labelMap:               labelMap,
		migratedDrafts:         make(map[uint64]string),
		draftsBySession:        make(map[string]string),
		attachmentsBySession:   make(map[string][]*ImageAttachment),
		submittingBySession:    make(map[string]bool),
		configPendingBySession: make(map[string]bool),
		configGenBySession:     make(map[string]uint64),
		reservedSlotsBySession: make(map[string]int),
		deletedSessions:        make(map[string]bool),
	}
}

func buildModelLabelIndex(entries []config.ModelEntry) (map[string]config.ModelEntry, []string) {
	baseCounts := make(map[string]int, len(entries))
	for _, e := range entries {
		baseCounts[e.DisplayLabel()]++
	}
	labelMap := make(map[string]config.ModelEntry, len(entries))
	labels := make([]string, 0, len(entries))
	for _, e := range entries {
		label := e.DisplayLabel()
		if baseCounts[label] > 1 && strings.TrimSpace(e.Provider) != "" {
			label = fmt.Sprintf("%s (%s)", label, e.Provider)
		}
		if _, exists := labelMap[label]; exists {
			label = fmt.Sprintf("%s [%s]", label, e.ID)
		}
		labelMap[label] = e
		labels = append(labels, label)
	}
	return labelMap, labels
}

func findLabelForEntry(entries []config.ModelEntry, labels []string, provider, modelID string) string {
	trimmedID := strings.TrimSpace(modelID)
	trimmedProvider := strings.TrimSpace(provider)
	if trimmedID == "" {
		return ""
	}
	// Exact provider+ID match first.
	for i, e := range entries {
		if e.ID == trimmedID && (trimmedProvider == "" || e.Provider == trimmedProvider) {
			return labels[i]
		}
	}
	// Fall back to ID-only match.
	for i, e := range entries {
		if e.ID == trimmedID {
			return labels[i]
		}
	}
	return trimmedID
}

// Bind records the UI context for posting background operation completions.
func (s *ComposerState) Bind(c *ui.Context) {
	if c == nil || s.disposed.Load() {
		return
	}
	s.mu.Lock()
	first := s.ctx == nil
	s.ctx = c
	s.mu.Unlock()
	if first {
		// Keep the source only while the same command token is being edited.
		ui.Watch(s.Draft.Get, func(text, _ string) {
			name, _ := compose.Slash(text, "")
			if pin, ok := s.draftCommands[s.currentSessionID]; ok && name != pin.Value {
				delete(s.draftCommands, s.currentSessionID)
			}
		})
	}
}

// Dispose cancels pending operations and clears focus callbacks. Idempotent.
func (s *ComposerState) Dispose() {
	if !s.disposed.CompareAndSwap(false, true) {
		return
	}
	s.baseCancel()
	s.mu.Lock()
	s.ctx = nil
	s.focusFn, s.inputState = nil, nil
	s.mu.Unlock()
}

// RegisterFocus installs the callback used to focus the composer TextArea.
func (s *ComposerState) RegisterFocus(fn func(), state func() (focused, composing bool)) {
	s.mu.Lock()
	s.focusFn, s.inputState = fn, state
	s.mu.Unlock()
}

// InputState queries the mounted editor on the UI thread.
func (s *ComposerState) InputState() (focused, composing bool) {
	s.mu.Lock()
	read := s.inputState
	s.mu.Unlock()
	if read == nil {
		return false, false
	}
	return read()
}

// FocusInput focuses the composer input if mounted.
func (s *ComposerState) FocusInput() {
	s.mu.Lock()
	fn := s.focusFn
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// SetDraftLauncher installs the cold-launch session creation bridge used when
// the user submits a message with no active session open.
func (s *ComposerState) SetDraftLauncher(l *DraftSessionLauncher) {
	s.mu.Lock()
	s.draftLauncher = l
	s.mu.Unlock()
}

// SetDraftCwd updates the target working directory for cold-launch draft mode.
func (s *ComposerState) SetDraftCwd(cwd string) {
	s.setDraftTarget(cwd, nil)
}
func (s *ComposerState) SetTreeProject(t *TreeTarget) { s.setDraftTarget(t.Tree.Path, t) }
func (s *ComposerState) setDraftTarget(cwd string, t *TreeTarget) {
	leave, e := workspace.Admit()
	if e != nil {
		s.ErrorMsg.Set(e.Error())
		return
	}
	defer leave()
	s.draftDirEpoch++
	s.DraftTree = t
	s.TreePending = false
	s.confirmProject = t != nil
	s.DraftExplicit = true
	s.DraftCwd.Set(strings.TrimSpace(cwd))
	s.DraftCwdIsFallback.Set(false)
	s.PendingDraftDirConfirm.Set(nil)
}

// SeedDefaultDraftCwd selects the first existing project directory from groups
// (or the user's home directory, marked as a fallback requiring confirmation
// before first send) if no draft directory has been picked yet.
func (s *ComposerState) SeedDefaultDraftCwd(groups []projects.ProjectView) {
	leave, e := workspace.Admit()
	if e != nil {
		s.ErrorMsg.Set(e.Error())
		return
	}
	defer leave()
	if s.TreePending || strings.TrimSpace(s.DraftCwd.Peek()) != "" {
		return
	}
	for _, g := range groups {
		if strings.TrimSpace(g.Cwd) != "" && g.Exists {
			s.DraftExplicit = false
			s.DraftCwd.Set(g.Cwd)
			s.DraftCwdIsFallback.Set(false)
			return
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		s.DraftExplicit = false
		s.DraftCwd.Set(home)
		s.DraftCwdIsFallback.Set(true)
	}
}

// ConfirmDraftDirAndSend clears the directory confirmation prompt and proceeds
// with submitting the cold-launch draft into the confirmed directory.
func (s *ComposerState) ConfirmDraftDirAndSend() {
	prompt := s.PendingDraftDirConfirm.Peek()
	if prompt == nil {
		return
	}
	s.PendingDraftDirConfirm.Set(nil)
	s.DraftCwdIsFallback.Set(false)
	s.confirmProject = false
	if !s.handleLocal() {
		s.submitDraftConfirmed(true)
	}
}

// DefaultNewSessionSelection returns the preferred provider-qualified model
// selection and thinking level for newly created sessions.
func (s *ComposerState) DefaultNewSessionSelection() (ModelSelection, bool) {
	sel := strings.TrimSpace(s.SelectedModel.Peek())
	var entry config.ModelEntry
	found := false
	if sel != "" {
		s.mu.Lock()
		entry, found = s.labelMap[sel]
		s.mu.Unlock()
	}
	if !found && s.hasDefault {
		entry = s.defaultEntry
		found = true
	}
	if !found && s.catalog != nil {
		entry, found = s.catalog.Default()
	}
	if !found || strings.TrimSpace(entry.ID) == "" {
		return ModelSelection{}, false
	}
	thinking := strings.TrimSpace(s.SelectedThinking.Peek())
	if thinking == "" {
		if entry.ThinkingLevel != "" {
			thinking = entry.ThinkingLevel
		} else if s.defaultThinking != "" {
			thinking = s.defaultThinking
		}
	}
	return ModelSelection{
		ID:            entry.ID,
		Provider:      entry.Provider,
		ThinkingLevel: thinking,
	}, true
}

// EnterBranchEdit stashes the current draft/attachments and loads originalText
// into the composer for editing a historical user message into a new branch.
func (s *ComposerState) EnterBranchEdit(originalText string, terminal ...compose.TerminalBlock) {
	s.editOpGen++
	if !s.hasBranchStash {
		s.stashedCommand = s.draftCommands[s.currentSessionID]
		s.stashedDraft = s.Draft.Peek()
		s.stashedTerminal = s.TerminalBlocks.Peek()
		s.stashedAttachments = slices.Clone(s.Attachments.Peek())
		s.hasBranchStash = true
	}
	delete(s.draftCommands, s.currentSessionID)
	blocks := make([]*compose.TerminalBlock, 0, len(terminal))
	for _, b := range terminal {
		blocks = append(blocks, &b)
	}
	s.TerminalBlocks.Set(blocks)
	s.Draft.Set(originalText)
	s.Attachments.Set(nil)
	s.ErrorMsg.Set("")
	s.FocusInput()
}

// ExitBranchEdit clears the temporary branch-edit stash, optionally restoring
// the stashed draft and attachments when the user cancels editing.
func (s *ComposerState) ExitBranchEdit(restore bool) {
	s.editOpGen++
	if !s.hasBranchStash {
		return
	}
	pin := s.stashedCommand
	delete(s.draftCommands, s.currentSessionID)
	draft := s.stashedDraft
	blocks := s.stashedTerminal
	atts := s.stashedAttachments
	s.hasBranchStash = false
	s.stashedCommand = compose.Candidate{}
	s.stashedDraft = ""
	s.stashedAttachments = nil
	s.stashedTerminal = nil
	if restore {
		s.PinCommand(pin)
		s.Draft.Set(draft)
		s.Attachments.Set(atts)
		s.TerminalBlocks.Set(blocks)
		s.ErrorMsg.Set("")
	}
}

// OnSessionSwitching preserves prevID's draft and attachments and restores
// nextID's saved draft and attachments. Same-ID reloads are no-ops.
func (s *ComposerState) OnSessionSwitching(prevID, nextID string) {
	if prevID == nextID {
		return
	}
	s.editOpGen++
	s.draftDirEpoch++
	if s.hasBranchStash {
		s.PinCommand(s.stashedCommand)
		s.terminalBySession[prevID] = s.stashedTerminal
		s.draftsBySession[prevID] = s.stashedDraft
		s.attachmentsBySession[prevID] = slices.Clone(s.stashedAttachments)
		s.hasBranchStash = false
		s.stashedCommand = compose.Candidate{}
		s.stashedDraft = ""
		s.stashedAttachments = nil
		s.stashedTerminal = nil
	} else {
		s.terminalBySession[prevID] = s.TerminalBlocks.Peek()
		s.draftsBySession[prevID] = s.Draft.Peek()
		s.attachmentsBySession[prevID] = slices.Clone(s.Attachments.Peek())
	}
	s.CommandDialog.Set(nil)
	s.currentSessionID = nextID
	s.TerminalBlocks.Set(s.terminalBySession[nextID])
	delete(s.terminalBySession, nextID)
	s.Draft.Set(s.draftsBySession[nextID])
	s.Attachments.Set(slices.Clone(s.attachmentsBySession[nextID]))
	s.Submitting.Set(s.submittingBySession[nextID])
	s.ConfigPending.Set(s.configPendingBySession[nextID])
	s.ErrorMsg.Set("")
}

// OnSessionDeleted clears persisted draft/attachment/config state for sessionID.
// When deleting the currently active session, it restores the saved cold-launch
// draft state (slot ""). Safe to call idempotently for active or inactive sessions.
func (s *ComposerState) OnSessionDeleted(sessionID string) {
	if sessionID == "" {
		return
	}
	delete(s.sessionDirs, sessionID)
	delete(s.draftCommands, sessionID)
	delete(s.draftsBySession, sessionID)
	delete(s.terminalBySession, sessionID)
	delete(s.attachmentsBySession, sessionID)
	delete(s.submittingBySession, sessionID)
	delete(s.configPendingBySession, sessionID)
	delete(s.configGenBySession, sessionID)
	delete(s.reservedSlotsBySession, sessionID)
	s.deletedSessions[sessionID] = true
	if s.currentSessionID == sessionID {
		s.editOpGen++
		s.draftDirEpoch++
		s.hasBranchStash = false
		s.stashedCommand = compose.Candidate{}
		s.stashedDraft = ""
		s.stashedAttachments = nil
		s.stashedTerminal = nil
		s.currentSessionID = ""
		s.TerminalBlocks.Set(nil)
		s.Draft.Set(s.draftsBySession[""])
		s.Attachments.Set(slices.Clone(s.attachmentsBySession[""]))
		s.Submitting.Set(s.submittingBySession[""])
		s.ConfigPending.Set(s.configPendingBySession[""])
		s.ErrorMsg.Set("")
	}
}

// SyncSessionModel updates SelectedModel and SelectedThinking to reflect the
// active session without triggering SetModel or SetThinkingLevel RPCs.
func (s *ComposerState) SyncSessionModel(model, provider, thinking string) {
	entries := s.AvailableModels.Peek()
	_, labels := buildModelLabelIndex(entries)
	if strings.TrimSpace(model) != "" {
		s.SelectedModel.Set(findLabelForEntry(entries, labels, provider, model))
	}
	th := strings.TrimSpace(thinking)
	if th == "" {
		th = "off"
	}
	s.SelectedThinking.Set(th)
}

// ReloadConfig refreshes AvailableModels and default selections after a live
// configuration change. When an active session is open, it preserves that
// session's active model/thinking selection and only refreshes its display label.
func (s *ComposerState) ReloadConfig(appCfg config.Config, catalog *config.Catalog) {
	s.mu.Lock()
	prevDefaultLabel := ""
	if s.hasDefault {
		prevEntries := s.AvailableModels.Peek()
		_, prevLabels := buildModelLabelIndex(prevEntries)
		prevDefaultLabel = findLabelForEntry(prevEntries, prevLabels, s.defaultEntry.Provider, s.defaultEntry.ID)
	}
	prevDefaultThinking := s.defaultThinking
	s.mu.Unlock()

	entries, defaultEntry, hasDefault, defaultThinking := ResolveConfiguredModels(appCfg, catalog)
	labelMap, labels := buildModelLabelIndex(entries)

	newDefaultLabel := ""
	if hasDefault {
		newDefaultLabel = findLabelForEntry(entries, labels, defaultEntry.Provider, defaultEntry.ID)
	} else if len(labels) > 0 {
		newDefaultLabel = labels[0]
	}

	s.mu.Lock()
	s.catalog = catalog
	s.labelMap = labelMap
	s.defaultEntry = defaultEntry
	s.hasDefault = hasDefault
	s.defaultThinking = defaultThinking
	s.mu.Unlock()

	s.CompletionRevision.Update(func(n uint64) uint64 { return n + 1 })
	s.AvailableModels.Set(entries)

	if s.currentSessionID != "" {
		if s.chat != nil && strings.TrimSpace(s.chat.Model.Peek()) != "" {
			s.SelectedModel.Set(findLabelForEntry(entries, labels, s.chat.Provider.Peek(), s.chat.Model.Peek()))
		}
		return
	}

	prevSel := strings.TrimSpace(s.SelectedModel.Peek())
	if _, ok := labelMap[prevSel]; prevSel == "" || !ok || prevSel == prevDefaultLabel {
		s.SelectedModel.Set(newDefaultLabel)
	}
	prevThink := strings.TrimSpace(s.SelectedThinking.Peek())
	if prevThink == "" || prevThink == prevDefaultThinking {
		s.SelectedThinking.Set(defaultThinking)
	}
}

// SubmitSend sends the current draft and attachments on an idle session.
func (s *ComposerState) SubmitSend() {
	s.submit(submitKindSend)
}

// SubmitSteer injects the current draft and attachments as a steering message.
func (s *ComposerState) SubmitSteer() {
	s.submit(submitKindSteer)
}

// SubmitFollowUp queues the current draft and attachments as a follow-up message.
func (s *ComposerState) SubmitFollowUp() {
	s.submit(submitKindFollowUp)
}

type submitKind int

const (
	submitKindSend submitKind = iota
	submitKindSteer
	submitKindFollowUp
)

func (s *ComposerState) submit(kind submitKind) {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	if s.handleLocal() {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok {
		// Allow cold-launch draft mode only when no session is displayed and
		// the user initiated a normal Send.
		if kind == submitKindSend && s.chat.SessionID.Peek() == "" {
			s.submitDraft()
		}
		return
	}
	if kind == submitKindSend && s.chat.EditingBranch.Peek() != nil {
		s.submitBranchEdit(sid)
		return
	}
	if s.submittingBySession[sid] || s.Submitting.Peek() || s.configPendingBySession[sid] {
		return
	}
	st := s.chat.Status.Peek().State
	switch kind {
	case submitKindSend:
		if st != runner.StateIdle {
			return
		}
	case submitKindSteer, submitKindFollowUp:
		if st != runner.StateRunning && st != runner.StateAwaitingApproval {
			return
		}
	}

	text := s.Draft.Peek()
	atts := s.Attachments.Peek()
	if strings.TrimSpace(text) == "" && len(atts) == 0 && len(s.TerminalBlocks.Peek()) == 0 {
		return
	}

	req, submittedAttIDs := s.request(text, atts)

	s.submittingBySession[sid] = true
	s.Submitting.Set(true)
	s.ErrorMsg.Set("")

	go func() {
		var err error
		switch kind {
		case submitKindSend:
			err = s.runner.Send(s.baseCtx, sid, req)
		case submitKindSteer:
			err = s.runner.Steer(s.baseCtx, sid, req)
		case submitKindFollowUp:
			err = s.runner.FollowUp(s.baseCtx, sid, req)
		}
		s.postUI(func() {
			delete(s.submittingBySession, sid)
			s.Submitting.Set(s.submittingBySession[s.currentSessionID])
			if err != nil {
				msg := err.Error()
				if errors.Is(err, runner.ErrExternalConflict) {
					msg = "会话在外部被修改，请先重新加载后再发送（草稿已保留）。"
				} else {
					msg = "发送失败：" + msg
				}
				if s.currentSessionID == sid {
					s.ErrorMsg.Set(msg)
				}
				if c := s.uiContext(); c != nil {
					c.Toast(msg)
				}
				return
			}
			// Adding blocks is locked during submission.
			if s.currentSessionID == sid {
				s.TerminalBlocks.Set(nil)
			} else {
				delete(s.terminalBySession, sid)
			}
			// Consume ONLY the exact draft text and attachment IDs that were submitted;
			// preserve any new edits or attachments added while the request was in flight.
			if s.currentSessionID == sid {
				if s.Draft.Peek() == text {
					delete(s.draftCommands, sid)
					s.Draft.Set("")
				}
				curAtts := s.Attachments.Peek()
				if len(curAtts) > 0 && len(submittedAttIDs) > 0 {
					kept := make([]*ImageAttachment, 0, len(curAtts))
					for _, a := range curAtts {
						if !submittedAttIDs[a.ID] {
							kept = append(kept, a)
						}
					}
					if len(kept) != len(curAtts) {
						s.Attachments.Set(kept)
					}
				}
				if strings.HasPrefix(s.ErrorMsg.Peek(), "发送失败：") || strings.HasPrefix(s.ErrorMsg.Peek(), "会话在外部被修改") {
					s.ErrorMsg.Set("")
				}
				return
			}
			if s.deletedSessions[sid] {
				return
			}
			if s.draftsBySession[sid] == text {
				delete(s.draftCommands, sid)
				delete(s.draftsBySession, sid)
			}
			if saved := s.attachmentsBySession[sid]; len(saved) > 0 && len(submittedAttIDs) > 0 {
				kept := make([]*ImageAttachment, 0, len(saved))
				for _, a := range saved {
					if !submittedAttIDs[a.ID] {
						kept = append(kept, a)
					}
				}
				if len(kept) == 0 {
					delete(s.attachmentsBySession, sid)
				} else {
					s.attachmentsBySession[sid] = kept
				}
			}
		})
	}()
}

func (s *ComposerState) submitBranchEdit(sid string) {
	if s.submittingBySession[sid] || s.Submitting.Peek() || s.configPendingBySession[sid] || s.chat.IsSessionBusyPeek() {
		return
	}
	text := s.Draft.Peek()
	atts := s.Attachments.Peek()
	if strings.TrimSpace(text) == "" && len(atts) == 0 && len(s.TerminalBlocks.Peek()) == 0 {
		return
	}
	req, submittedAttIDs := s.request(text, atts)
	myEditGen := s.editOpGen
	s.submittingBySession[sid] = true
	s.Submitting.Set(true)
	s.ErrorMsg.Set("")

	s.chat.SubmitEditFrom(req, func(err error) {
		delete(s.submittingBySession, sid)
		s.Submitting.Set(s.submittingBySession[s.currentSessionID])
		if err != nil {
			msg := "创建新分支失败：" + err.Error()
			if errors.Is(err, runner.ErrExternalConflict) {
				msg = "会话在外部被修改，请先重新加载后再创建分支（内容已保留）。"
			}
			if s.currentSessionID == sid && s.editOpGen == myEditGen {
				s.ErrorMsg.Set(msg)
			}
			if c := s.uiContext(); c != nil {
				c.Toast(msg)
			}
			return
		}
		// Only consume the exact submitted payload when this edit session token
		// is still active — never wipe a restored original draft or newer edits.
		if s.currentSessionID == sid && s.editOpGen == myEditGen {
			s.TerminalBlocks.Set(nil)
			if s.Draft.Peek() == text {
				delete(s.draftCommands, sid)
				s.Draft.Set("")
			}
			curAtts := s.Attachments.Peek()
			if len(curAtts) > 0 && len(submittedAttIDs) > 0 {
				kept := make([]*ImageAttachment, 0, len(curAtts))
				for _, a := range curAtts {
					if !submittedAttIDs[a.ID] {
						kept = append(kept, a)
					}
				}
				if len(kept) != len(curAtts) {
					s.Attachments.Set(kept)
				}
			}
			s.ErrorMsg.Set("")
		}
	})
}

func (s *ComposerState) submitDraft() {
	s.submitDraftConfirmed(false)
}

func (s *ComposerState) submitDraftConfirmed(skipDirConfirm bool) {
	s.mu.Lock()
	launcher := s.draftLauncher
	s.mu.Unlock()
	if launcher == nil || launcher.CreateSession == nil {
		return
	}
	if s.submittingBySession[""] || s.Submitting.Peek() || s.ConfigPending.Peek() {
		return
	}
	text := s.Draft.Peek()
	atts := s.Attachments.Peek()
	if strings.TrimSpace(text) == "" && len(atts) == 0 && len(s.TerminalBlocks.Peek()) == 0 {
		return
	}

	if s.TreePending {
		s.ErrorMsg.Set("请等待工作树核对完成，或重新选择项目目录")
		return
	}
	cwd := strings.TrimSpace(s.DraftCwd.Peek())
	if cwd == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			if !skipDirConfirm {
				s.PendingDraftDirConfirm.Set(&DraftDirConfirmPrompt{
					TargetDir:  home,
					Reason:     "尚未选择项目目录，是否改为在用户主目录中发起会话？",
					IsFallback: true,
				})
				return
			}
			cwd = home
			s.DraftExplicit = false
			s.DraftCwd.Set(home)
			s.DraftCwdIsFallback.Set(false)
		}
	} else if !skipDirConfirm {
		if s.DraftCwdIsFallback.Peek() {
			s.PendingDraftDirConfirm.Set(&DraftDirConfirmPrompt{
				TargetDir:  cwd,
				Reason:     "当前未登记可用项目目录，将回退到用户主目录发起会话。请确认目标目录。",
				IsFallback: true,
			})
			return
		}
		if s.confirmProject {
			s.PendingDraftDirConfirm.Set(&DraftDirConfirmPrompt{TargetDir: cwd, Reason: "将在新窗口所选的项目目录中发起会话。请确认目标目录。", IsFallback: true})
			return
		}
	}
	if cwd == "" {
		s.ErrorMsg.Set("请先选择项目目录后再发送")
		return
	}
	sel, ok := s.DefaultNewSessionSelection()
	if !ok || strings.TrimSpace(sel.ID) == "" {
		msg := "请先配置默认模型后再发送"
		s.ErrorMsg.Set(msg)
		if c := s.uiContext(); c != nil {
			c.Toast(msg)
		}
		return
	}

	req, submittedAttIDs := s.request(text, atts)

	var navGen uint64
	if launcher.BeginNavigation != nil {
		navGen = launcher.BeginNavigation()
	}
	s.submittingBySession[""] = true
	s.Submitting.Set(true)
	s.ErrorMsg.Set("")

	tree := s.DraftTree
	go func() {
		if launcher.StatDir != nil && !launcher.StatDir(cwd) {
			s.postUI(func() {
				delete(s.submittingBySession, "")
				s.Submitting.Set(s.submittingBySession[s.currentSessionID])
				if s.currentSessionID == "" && s.DraftCwd.Peek() == cwd && (launcher.IsLatestNavigation == nil || launcher.IsLatestNavigation(navGen)) {
					s.PendingDraftDirConfirm.Set(&DraftDirConfirmPrompt{TargetDir: cwd, Reason: "所选工作目录当前不存在或不可访问，请重新选择目录。"})
				}
			})
			return
		}
		var snap *runner.SessionSnapshot
		err := tree.Check(s.baseCtx, cwd)
		if err == nil {
			ctx := s.baseCtx
			if tree != nil {
				ctx = runner.WithTreeTarget(ctx, tree)
			}
			snap, err = launcher.CreateSession(ctx, cwd, sel)
			if err == nil && tree != nil {
				err = tree.Check(ctx, snap.Cwd)
			}
		}
		if err == nil && tree != nil {
			err = s.runner.Send(runner.WithTreeTarget(s.baseCtx, tree), snap.SessionID, req)
		}
		if err != nil {
			s.postUI(func() {
				delete(s.submittingBySession, "")
				s.Submitting.Set(s.submittingBySession[s.currentSessionID])
				msg := "新建会话失败：" + err.Error()
				if tree != nil && snap != nil {
					msg = fmt.Sprintf("会话 %s 已创建，首次发送未完成。草稿已保留，请从侧栏核对会话或删除空会话，重新选择工作树后再试。%s", snap.SessionID, err)
					if s.DraftTree == tree {
						s.TreePending = true
					}
					if launcher.RefreshList != nil {
						launcher.RefreshList()
					}
				}
				if s.currentSessionID == "" {
					s.ErrorMsg.Set(msg)
				}
				if c := s.uiContext(); c != nil {
					c.Toast(msg)
				}
			})
			return
		}

		var sendErr error
		if tree == nil {
			sendErr = s.runner.Send(s.baseCtx, snap.SessionID, req)
		}
		s.postUI(func() {
			delete(s.submittingBySession, "")
			s.Submitting.Set(s.submittingBySession[s.currentSessionID])
			if launcher.RefreshList != nil {
				launcher.RefreshList()
			}

			isLatest := launcher.IsLatestNavigation == nil || launcher.IsLatestNavigation(navGen)
			if sendErr == nil {
				// Consume only the submitted text and attachment IDs from the draft.
				var remDraft string
				var remAtts []*ImageAttachment
				if s.currentSessionID == "" {
					if s.Draft.Peek() != text {
						remDraft = s.Draft.Peek()
					}
					for _, a := range s.Attachments.Peek() {
						if !submittedAttIDs[a.ID] {
							remAtts = append(remAtts, a)
						}
					}
					if remDraft == "" {
						delete(s.draftCommands, "")
					}
					s.Draft.Set(remDraft)
					s.Attachments.Set(remAtts)
					s.ErrorMsg.Set("")
				} else {
					if s.draftsBySession[""] == text {
						delete(s.draftCommands, "")
						delete(s.draftsBySession, "")
					}
					if saved := s.attachmentsBySession[""]; len(saved) > 0 && len(submittedAttIDs) > 0 {
						kept := make([]*ImageAttachment, 0, len(saved))
						for _, a := range saved {
							if !submittedAttIDs[a.ID] {
								kept = append(kept, a)
							}
						}
						if len(kept) == 0 {
							delete(s.attachmentsBySession, "")
						} else {
							s.attachmentsBySession[""] = kept
						}
					}
				}
			}
			// Bind first. OnSessionSwitching caches the cold draft. Only move it
			// (including outstanding attachment decodes) after we actually own
			// the new session. Otherwise it stays editable in this window.
			if isLatest && s.currentSessionID == "" && launcher.OnSessionReady != nil {
				launcher.OnSessionReady(snap, navGen)
				if s.currentSessionID == snap.SessionID && snap.SessionID != "" {
					s.migrateColdDraftTo(snap.SessionID)
					s.TerminalBlocks.Set(nil)
					s.Draft.Set(s.draftsBySession[""])
					s.Attachments.Set(s.attachmentsBySession[""])
					delete(s.draftCommands, "")
					delete(s.draftsBySession, "")
					delete(s.attachmentsBySession, "")
				}
			}
			if sendErr != nil {
				msg := "发送失败：" + sendErr.Error()
				if errors.Is(sendErr, runner.ErrExternalConflict) {
					msg = "会话在外部被修改，请先重新加载后再发送（草稿已保留）。"
				}
				if c := s.uiContext(); c != nil {
					c.Toast(msg)
				}
				if isLatest && (s.currentSessionID == "" || s.currentSessionID == snap.SessionID) {
					s.ErrorMsg.Set(msg)
				}
			}
		})
	}()
}

func (s *ComposerState) currentDecodeTarget() decodeTarget {
	return decodeTarget{sessionID: s.currentSessionID, coldEpoch: s.coldDraftEpoch}
}

func (s *ComposerState) resolveTarget(t decodeTarget) string {
	if t.sessionID != "" {
		return t.sessionID
	}
	if sid, ok := s.migratedDrafts[t.coldEpoch]; ok {
		return sid
	}
	return ""
}

func (s *ComposerState) migrateColdDraftTo(newSID string) {
	if newSID == "" {
		return
	}
	if pin, ok := s.draftCommands[""]; ok {
		if name, _ := compose.Slash(s.draftsBySession[""], ""); name == pin.Value {
			s.draftCommands[newSID] = pin
		}
		delete(s.draftCommands, "")
	}
	s.migratedDrafts[s.coldDraftEpoch] = newSID
	s.coldDraftEpoch++
	s.draftDirEpoch++
	if pending := s.reservedSlotsBySession[""]; pending > 0 {
		s.reservedSlotsBySession[newSID] += pending
		delete(s.reservedSlotsBySession, "")
	}
}

func (s *ComposerState) decodeThumbnail(raw []byte, maxSide int) (ui.ImageSource, error) {
	s.mu.Lock()
	fn := s.decodeThumbFn
	s.mu.Unlock()
	if fn != nil {
		return fn(raw, maxSide)
	}
	return ui.DecodeBitmapScaled(raw, maxSide)
}

// AddImageBytes validates, reserves an attachment slot, decodes a bounded
// thumbnail off the UI thread, and appends the attachment.
func (s *ComposerState) AddImageBytes(name, mimeType string, raw []byte) {
	if s.disposed.Load() {
		return
	}
	if len(raw) == 0 {
		s.ErrorMsg.Set("图片数据为空")
		return
	}
	if len(raw) > MaxImageBytes {
		s.ErrorMsg.Set(fmt.Sprintf("图片 %s 超过大小上限（20 MB）", name))
		return
	}
	target := s.currentDecodeTarget()
	if len(s.Attachments.Peek())+s.reservedSlotsBySession[target.sessionID] >= MaxImageAttachments {
		s.ErrorMsg.Set(fmt.Sprintf("最多支持 %d 张图片附件", MaxImageAttachments))
		return
	}
	s.reservedSlotsBySession[target.sessionID]++
	data := slices.Clone(raw)
	go func() {
		defer s.releaseSlot(target)
		s.decodeAndAppend(target, name, mimeType, data)
	}()
}

// ImageTarget identifies the originating session or cold-launch draft slot
// captured when an asynchronous image picker starts.
type ImageTarget struct {
	target decodeTarget
}

// CaptureTarget returns the active session/draft target synchronously on the UI thread.
func (s *ComposerState) CaptureTarget() ImageTarget {
	return ImageTarget{target: s.currentDecodeTarget()}
}

// CaptureDraftEpoch returns the current draft directory epoch on the UI thread,
// advancing on session switches (including A -> B -> A) and draft cwd changes.
func (s *ComposerState) CaptureDraftEpoch() uint64 {
	return s.draftDirEpoch
}

// IsDraftEpoch reports whether the composer is still on the same cold-launch
// draft directory epoch.
func (s *ComposerState) IsDraftEpoch(epoch uint64) bool {
	return s.currentSessionID == "" && s.draftDirEpoch == epoch
}

// SetDraftCwdIfEpoch updates DraftCwd only when the composer is still on the
// same cold-launch draft directory epoch that opened the directory picker.
func (s *ComposerState) SetDraftCwdIfEpoch(epoch uint64, cwd string) bool {
	if !s.IsDraftEpoch(epoch) {
		return false
	}
	s.SetDraftCwd(cwd)
	return true
}

// AddFiles validates dropped file paths, reserves slots synchronously on the UI
// thread, reads image bytes off the UI thread, checks dimensions/pixels, and
// decodes bounded thumbnails.
func (s *ComposerState) AddFiles(paths []string) {
	s.AddFilesToTarget(s.CaptureTarget(), paths)
}

// AddFilesToTarget attaches image paths to the exact session/draft target that
// initiated the file picker, even if the user switched sessions while waiting.
func (s *ComposerState) AddFilesToTarget(imgTarget ImageTarget, paths []string) {
	if s.disposed.Load() || len(paths) == 0 {
		return
	}
	target := imgTarget.target
	resolvedSID := s.resolveTarget(target)
	if resolvedSID != "" && s.deletedSessions[resolvedSID] {
		return
	}
	var curCount int
	if resolvedSID == s.currentSessionID {
		curCount = len(s.Attachments.Peek())
	} else {
		curCount = len(s.attachmentsBySession[resolvedSID])
	}
	remaining := MaxImageAttachments - curCount - s.reservedSlotsBySession[resolvedSID]
	if remaining <= 0 {
		s.setTargetErrorUI(resolvedSID, fmt.Sprintf("最多支持 %d 张图片附件", MaxImageAttachments))
		return
	}

	type pendingFile struct {
		path string
		mime string
		name string
	}
	var validPaths []pendingFile
	var rejected []string
	for _, p := range paths {
		ext := strings.ToLower(filepath.Ext(p))
		mime, ok := supportedImageExts[ext]
		if !ok {
			rejected = append(rejected, filepath.Base(p))
			continue
		}
		if len(validPaths) >= remaining {
			s.setTargetErrorUI(resolvedSID, fmt.Sprintf("最多支持 %d 张图片附件，多余文件已忽略", MaxImageAttachments))
			break
		}
		validPaths = append(validPaths, pendingFile{path: p, mime: mime, name: filepath.Base(p)})
	}

	if len(rejected) > 0 {
		s.setTargetErrorUI(resolvedSID, "不支持的文件格式："+strings.Join(rejected, ", ")+"（仅支持 PNG/JPG/GIF）")
	}
	if len(validPaths) == 0 {
		return
	}

	s.reservedSlotsBySession[resolvedSID] += len(validPaths)
	go func() {
		for _, item := range validPaths {
			if s.disposed.Load() {
				s.releaseSlot(target)
				continue
			}
			s.processFileAndRelease(target, item.path, item.name, item.mime)
		}
	}()
}

func (s *ComposerState) processFileAndRelease(target decodeTarget, path, name, fallbackMIME string) {
	defer s.releaseSlot(target)

	info, err := os.Stat(path)
	if err != nil {
		s.setTargetError(target, fmt.Sprintf("读取图片 %s 失败：%v", name, err))
		return
	}
	if info.Size() > MaxImageBytes {
		s.setTargetError(target, fmt.Sprintf("图片 %s 超过大小上限（20 MB）", name))
		return
	}
	f, err := os.Open(path)
	if err != nil {
		s.setTargetError(target, fmt.Sprintf("打开图片 %s 失败：%v", name, err))
		return
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, MaxImageBytes+1))
	_ = f.Close()
	if readErr != nil {
		s.setTargetError(target, fmt.Sprintf("读取图片 %s 失败：%v", name, readErr))
		return
	}
	if len(raw) > MaxImageBytes {
		s.setTargetError(target, fmt.Sprintf("图片 %s 超过大小上限（20 MB）", name))
		return
	}
	s.decodeAndAppend(target, name, fallbackMIME, raw)
}

func (s *ComposerState) releaseSlot(target decodeTarget) {
	s.postUI(func() {
		targetSID := s.resolveTarget(target)
		if targetSID != "" && s.deletedSessions[targetSID] {
			delete(s.reservedSlotsBySession, targetSID)
			return
		}
		if n := s.reservedSlotsBySession[targetSID]; n <= 1 {
			delete(s.reservedSlotsBySession, targetSID)
		} else {
			s.reservedSlotsBySession[targetSID] = n - 1
		}
	})
}

func (s *ComposerState) setTargetErrorUI(targetSID, msg string) {
	if s.currentSessionID == targetSID {
		s.ErrorMsg.Set(msg)
	}
}

func (s *ComposerState) setTargetError(target decodeTarget, msg string) {
	s.postUI(func() {
		s.setTargetErrorUI(s.resolveTarget(target), msg)
	})
}

func (s *ComposerState) decodeAndAppend(target decodeTarget, name, _ string, raw []byte) {
	if s.disposed.Load() {
		return
	}

	// Validate format, dimensions, and total pixel budget BEFORE full raster decoding.
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		s.setTargetError(target, fmt.Sprintf("图片 %s 格式无效或暂不支持预览", name))
		return
	}
	realMIME, ok := decodedFormatMIME[format]
	if !ok {
		s.setTargetError(target, fmt.Sprintf("不支持的图片格式：%s（%s）", format, name))
		return
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxImageDimension || cfg.Height > MaxImageDimension || int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		s.setTargetError(target, fmt.Sprintf("图片 %s 分辨率超过安全上限（%dx%d）", name, cfg.Width, cfg.Height))
		return
	}

	// Bound concurrent raster decodes to prevent memory spikes during rapid drops.
	select {
	case s.decodeSem <- struct{}{}:
		defer func() { <-s.decodeSem }()
	case <-s.baseCtx.Done():
		return
	}
	if s.disposed.Load() {
		return
	}

	preview, err := s.decodeThumbnail(raw, ThumbnailMaxSide)
	if err != nil || preview == nil {
		s.setTargetError(target, fmt.Sprintf("图片 %s 解码失败", name))
		return
	}
	att := &ImageAttachment{
		ID:        fmt.Sprintf("att-%d", s.nextAttID.Add(1)),
		Name:      name,
		MIMEType:  realMIME,
		Bytes:     raw,
		SizeBytes: len(raw),
		Preview:   preview,
	}
	s.postUI(func() {
		targetSID := s.resolveTarget(target)
		if targetSID != "" && s.deletedSessions[targetSID] {
			return
		}
		if s.currentSessionID == targetSID {
			cur := s.Attachments.Peek()
			if len(cur) >= MaxImageAttachments {
				s.ErrorMsg.Set(fmt.Sprintf("最多支持 %d 张图片附件", MaxImageAttachments))
				return
			}
			next := slices.Clone(cur)
			next = append(next, att)
			s.Attachments.Set(next)
			if strings.HasPrefix(s.ErrorMsg.Peek(), "最多支持") {
				s.ErrorMsg.Set("")
			}
			return
		}
		saved := slices.Clone(s.attachmentsBySession[targetSID])
		if len(saved) >= MaxImageAttachments {
			return
		}
		s.attachmentsBySession[targetSID] = append(saved, att)
	})
}

// RemoveAttachment removes the attachment with id from the current draft.
func (s *ComposerState) RemoveAttachment(id string) {
	if id == "" {
		return
	}
	cur := s.Attachments.Peek()
	idx := slices.IndexFunc(cur, func(a *ImageAttachment) bool { return a != nil && a.ID == id })
	if idx < 0 {
		return
	}
	next := slices.Delete(slices.Clone(cur), idx, idx+1)
	s.Attachments.Set(next)
}

// ApplySelectedModel sends SetModel for the user's selected catalog entry,
// blocking sends and subsequent config edits until the switch settles.
func (s *ComposerState) ApplySelectedModel() { s.applySelectedModel(nil) }

func (s *ComposerState) applySelectedModel(done func()) {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok {
		return
	}
	if s.chat.Status.Peek().State != runner.StateIdle || s.configPendingBySession[sid] || s.submittingBySession[sid] {
		s.revertModelIfDisplayed(sid)
		return
	}
	label := strings.TrimSpace(s.SelectedModel.Peek())
	if label == "" {
		return
	}
	s.mu.Lock()
	entry, found := s.labelMap[label]
	s.mu.Unlock()
	modelID := label
	var opts []agent.SetModelOption
	provider := ""
	if found {
		modelID = entry.ID
		provider = entry.Provider
		if provider != "" {
			opts = append(opts, agent.WithModelProvider(provider))
		}
	}

	myGen := s.beginConfigUpdate(sid)
	go func() {
		err := s.runner.SetModel(s.baseCtx, sid, modelID, opts...)
		s.postUI(func() {
			s.endConfigUpdate(sid, myGen)
			if err != nil {
				s.revertModelIfDisplayed(sid)
				msg := "切换模型失败：" + err.Error()
				if cur, ok := s.chat.DisplayedSessionID(); ok && cur == sid {
					s.ErrorMsg.Set(msg)
				}
				if c := s.uiContext(); c != nil {
					c.Toast(msg)
				}
				return
			}
			if cur, ok := s.chat.DisplayedSessionID(); ok && cur == sid {
				s.chat.Model.Set(modelID)
				if provider != "" {
					s.chat.Provider.Set(provider)
				}
				entries := s.AvailableModels.Peek()
				_, labels := buildModelLabelIndex(entries)
				s.SelectedModel.Set(findLabelForEntry(entries, labels, provider, modelID))
				s.ErrorMsg.Set("")
			}
			if done != nil {
				done()
			}
		})
	}()
}

// ApplySelectedThinking sends SetThinkingLevel for the user's selection,
// blocking sends and subsequent config edits until the switch settles.
func (s *ComposerState) ApplySelectedThinking() { s.applySelectedThinking(nil) }

func (s *ComposerState) applySelectedThinking(done func()) {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok {
		return
	}
	if s.chat.Status.Peek().State != runner.StateIdle || s.configPendingBySession[sid] || s.submittingBySession[sid] {
		s.revertThinkingIfDisplayed(sid)
		return
	}
	level := strings.TrimSpace(s.SelectedThinking.Peek())
	if level == "" {
		return
	}

	myGen := s.beginConfigUpdate(sid)
	go func() {
		err := s.runner.SetThinkingLevel(s.baseCtx, sid, level)
		s.postUI(func() {
			s.endConfigUpdate(sid, myGen)
			if err != nil {
				s.revertThinkingIfDisplayed(sid)
				msg := "切换思考等级失败：" + err.Error()
				if cur, ok := s.chat.DisplayedSessionID(); ok && cur == sid {
					s.ErrorMsg.Set(msg)
				}
				if c := s.uiContext(); c != nil {
					c.Toast(msg)
				}
				return
			}
			if cur, ok := s.chat.DisplayedSessionID(); ok && cur == sid {
				s.chat.Thinking.Set(level)
				s.SelectedThinking.Set(level)
				s.ErrorMsg.Set("")
			}
			if done != nil {
				done()
			}
		})
	}()
}

func (s *ComposerState) beginConfigUpdate(sid string) uint64 {
	s.configGenBySession[sid]++
	gen := s.configGenBySession[sid]
	s.configPendingBySession[sid] = true
	if s.currentSessionID == sid {
		s.ConfigPending.Set(true)
	}
	return gen
}

func (s *ComposerState) endConfigUpdate(sid string, gen uint64) {
	if s.deletedSessions[sid] || s.configGenBySession[sid] != gen {
		return
	}
	delete(s.configPendingBySession, sid)
	if s.currentSessionID == sid {
		s.ConfigPending.Set(false)
	}
}

// TriggerCompact manually compacts context for the active idle session.
func (s *ComposerState) TriggerCompact() { s.triggerCompact(nil) }

func (s *ComposerState) triggerCompact(done func()) {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok || s.chat.Status.Peek().State != runner.StateIdle || s.configPendingBySession[sid] || s.submittingBySession[sid] {
		return
	}

	gen := s.beginConfigUpdate(sid)
	go func() {
		res, err := s.runner.Compact(s.baseCtx, sid, "")
		s.postUI(func() {
			s.endConfigUpdate(sid, gen)
			if err != nil {
				msg := "压缩失败：" + err.Error()
				if cur, ok := s.chat.DisplayedSessionID(); ok && cur == sid {
					s.ErrorMsg.Set(msg)
				}
				if c := s.uiContext(); c != nil {
					c.Toast(msg)
				}
				return
			}
			if c := s.uiContext(); c != nil {
				c.Toast(FormatCompactToast(res))
			}
			if done != nil {
				done()
			}
		})
	}()
}

// AbortCurrent aborts the currently active run (including pending approvals).
func (s *ComposerState) AbortCurrent() {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok {
		return
	}
	st := s.chat.Status.Peek().State
	if st != runner.StateRunning && st != runner.StateAwaitingApproval {
		return
	}
	go func() {
		if err := s.runner.Abort(sid); err != nil {
			errMsg := "中止失败：" + err.Error()
			s.postUI(func() {
				if c := s.uiContext(); c != nil {
					c.Toast(errMsg)
				}
			})
		}
	}()
}

func (s *ComposerState) revertModelIfDisplayed(sid string) {
	if cur, ok := s.chat.DisplayedSessionID(); ok && cur == sid {
		entries := s.AvailableModels.Peek()
		_, labels := buildModelLabelIndex(entries)
		s.SelectedModel.Set(findLabelForEntry(entries, labels, s.chat.Provider.Peek(), s.chat.Model.Peek()))
	}
}

func (s *ComposerState) revertThinkingIfDisplayed(sid string) {
	if cur, ok := s.chat.DisplayedSessionID(); ok && cur == sid {
		th := strings.TrimSpace(s.chat.Thinking.Peek())
		if th == "" {
			th = "off"
		}
		s.SelectedThinking.Set(th)
	}
}

func (s *ComposerState) uiContext() *ui.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctx
}

func (s *ComposerState) postUI(fn func()) {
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
