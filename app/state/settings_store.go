package state

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/settings"
)

const (
	discoverTimeout = 15 * time.Second
	probeTimeout    = 5 * time.Second
)

// SettingsService abstracts core/settings.Service for UI state and testing.
type SettingsService interface {
	Load() (settings.ConfigSnapshot, error)
	SaveConfig(cfg config.Config) (settings.ConfigSnapshot, error)
	SetDefaultModel(modelID, provider string) (settings.ConfigSnapshot, error)
	UpsertModel(entry config.ModelEntry) (settings.ConfigSnapshot, error)
	ReplaceModel(origProvider, origID string, entry config.ModelEntry) (settings.ConfigSnapshot, error)
	DeleteModel(provider, id string) (settings.ConfigSnapshot, error)
	DiscoverModels(ctx context.Context, req config.DiscoverRequest) ([]config.ModelEntry, error)
	ImportDiscoveredModels(entries []config.ModelEntry) (settings.ConfigSnapshot, error)
	CredentialOverview() (settings.CredentialOverview, error)
	SetCredential(name, value string) error
	DeleteCredential(name string) error
	ClearInlineAPIKey() (settings.ConfigSnapshot, error)
	BindProviderCredential(provider, credName string) (settings.ConfigSnapshot, bool, error)
	ListTrustedDirs() []trust.Entry
	SetDirectoryTrust(dir string, dec trust.Decision) error
	ForgetDirectoryTrust(dir string) error
	ListExtensions(activeCwd string) (settings.ExtensionsSnapshot, error)
	LoadSkillDetail(skillPath string) (config.SkillDetail, error)
	LoadTemplateBody(path string) (string, error)
	SetPluginEnabled(nameOrPath string, enabled bool) (settings.ConfigSnapshot, error)
	ProbePlugin(ctx context.Context, pluginPath string) (config.PluginDetail, error)
	Subscribe(fn func(settings.ChangeEvent)) func()
}

var _ SettingsService = (*settings.Service)(nil)

// CredInputMode classifies how a credential value is entered in the UI.
type CredInputMode string

const (
	CredModeLiteral CredInputMode = "literal"
	CredModeEnv     CredInputMode = "env"
	CredModeCommand CredInputMode = "command"
)

// ModelDraft holds editable signals for the add/edit [[models]] dialog.
type ModelDraft struct {
	IsEdit       bool
	OrigProvider string
	OrigID       string
	baseEntry    config.ModelEntry

	ID            *ui.Signal[string]
	Label         *ui.Signal[string]
	Provider      *ui.Signal[string]
	Protocol      *ui.Signal[string]
	BaseURL       *ui.Signal[string]
	Credential    *ui.Signal[string]
	ThinkingLevel *ui.Signal[string]
	ContextWindow *ui.Signal[string]
	Rank          *ui.Signal[string]
	Badge         *ui.Signal[string]
	Tags          *ui.Signal[string]

	// Collapsible advanced parameters.
	AdvancedOpen         *ui.Signal[bool]
	SamplingLevel        *ui.Signal[string]
	SamplingTemp         *ui.Signal[string]
	SamplingTopP         *ui.Signal[string]
	SamplingMap          *ui.Signal[map[string]config.SamplingParams]
	CompactionMaxContext *ui.Signal[string]
	CompactionReserved   *ui.Signal[string]
	ImageMaxWidth        *ui.Signal[string]
	ImageMaxHeight       *ui.Signal[string]
	ImageMaxBytes        *ui.Signal[string]

	ErrorMsg *ui.Signal[string]
}

// CredentialDraft holds signals for the add/update credential dialog.
// SecretInput is strictly wiped on save, cancel, close, and Dispose.
type CredentialDraft struct {
	Name         *ui.Signal[string]
	BindProvider string
	IsEdit       bool
	Mode         *ui.Signal[CredInputMode]
	SecretInput  *ui.Signal[string]
	MaskSecret   *ui.Signal[bool]
	ErrorMsg     *ui.Signal[string]
}

type trustOp struct {
	dir       string
	dec       trust.Decision
	forget    bool
	activeCwd string
}

// TemplatePreview holds the lazily loaded body of a prompt template.
type TemplatePreview struct {
	Summary config.TemplateSummary
	Body    string
}

// CredentialBindRetry tracks a credential that was saved successfully while
// its Provider binding failed, so the user can retry only the binding step.
type CredentialBindRetry struct {
	Provider string
	CredName string
}

// Settings deep links are independent of category order and translated labels.
const (
	SettingsGeneral     = "general"
	SettingsModels      = "models"
	SettingsCredentials = "credentials"
	SettingsTrust       = "trust"
	SettingsExtensions  = "extensions"
	SettingsAppearance  = "appearance"
	SettingsAbout       = "about"
)

// SettingsState manages reactive state for the Settings & Extensions center.
type SettingsState struct {
	ActiveTab *ui.Signal[string]
	Loading   *ui.Signal[bool]
	Saving    *ui.Signal[bool]
	ErrorMsg  *ui.Signal[string]
	NoticeMsg *ui.Signal[string]
	ActiveCwd *ui.Signal[string]

	// Tab 1: Models & Provider.
	ConfigSnap            *ui.Signal[settings.ConfigSnapshot]
	Models                *ui.Signal[[]config.ModelEntry]
	Diagnostics           *ui.Signal[[]config.Diagnostic]
	DefaultModel          *ui.Signal[string]
	DefaultThinking       *ui.Signal[string]
	DefaultProvider       *ui.Signal[string]
	DefaultProtocol       *ui.Signal[string]
	DefaultBaseURL        *ui.Signal[string]
	DefaultCredential     *ui.Signal[string]
	DefaultModelOptions   ui.Reader[[]string]
	DefaultsDirty         ui.Reader[bool]
	DefaultsReady         *ui.Signal[bool]
	conflicts             *ui.Signal[[6]bool]
	submitted             *[6]string
	EditingModel          *ui.Signal[*ModelDraft]
	DiscoverOpen          *ui.Signal[bool]
	Discovering           *ui.Signal[bool]
	DiscoverProvider      *ui.Signal[string]
	DiscoverBaseURL       *ui.Signal[string]
	DiscoverProtocol      *ui.Signal[string]
	DiscoverCredential    *ui.Signal[string]
	Discovered            *ui.Signal[[]config.ModelEntry]
	DiscoverSelected      *ui.Signal[map[string]bool]
	DiscoverSelectedCount ui.Reader[int]
	DiscoverError         *ui.Signal[string]

	// Tab 2: Credentials.
	CredOverview     *ui.Signal[settings.CredentialOverview]
	CredModal        *ui.Signal[*CredentialDraft]
	PendingBindRetry *ui.Signal[*CredentialBindRetry]

	// Tab 3: Directory Trust.
	TrustedDirs        *ui.Signal[[]trust.Entry]
	TrustPending       *ui.Signal[map[string]bool]
	TrustRevokedNotice *ui.Signal[string]

	// Pending operation after confirming unsaved defaults.
	PendingLeave     *ui.Signal[bool]
	leaveFn          func()
	leaveSeq         atomic.Uint64
	Extensions       *ui.Signal[settings.ExtensionsSnapshot]
	ExtSubTab        *ui.Signal[int]
	SelectedSkill    *ui.Signal[*config.SkillDetail]
	LoadingSkill     *ui.Signal[bool]
	SelectedTemplate *ui.Signal[*TemplatePreview]
	LoadingTemplate  *ui.Signal[bool]
	ProbedPlugins    *ui.Signal[map[string]config.PluginDetail]
	ProbingPlugin    *ui.Signal[string]

	svc        SettingsService
	baseCtx    context.Context
	baseCancel context.CancelFunc
	disposed   atomic.Bool

	mu                sync.Mutex
	ctx               *ui.Context
	refreshGen        atomic.Uint64
	configEpoch       atomic.Uint64
	credEpoch         atomic.Uint64
	trustEpoch        atomic.Uint64
	extEpoch          atomic.Uint64
	skillGen          atomic.Uint64
	tplGen            atomic.Uint64
	discoverGen       atomic.Uint64
	discoverCancelGen uint64
	discoverCancel    context.CancelFunc
	discoverReqKey    string
	probeCancelByID   map[string]context.CancelFunc

	// UI-thread only monotonic revision guard for ConfigSnapshot.
	lastConfigRev uint64

	// Serialized FIFO trust mutation queue (prevents revoke being overwritten by earlier grant).
	trustMu             sync.Mutex
	trustRefreshPending bool // UI thread only, refresh after queued trust mutations
	trustRunning        bool
	trustQ              []trustOp
	trustPendingCnts    map[string]int
}

// NewSettingsState creates a SettingsState backed by svc.
func NewSettingsState(svc SettingsService) *SettingsState {
	baseCtx, baseCancel := context.WithCancel(context.Background())

	configSnap := ui.NewSignalFunc(settings.ConfigSnapshot{}, nil)
	models := ui.NewSignalFunc([]config.ModelEntry(nil), nil)
	defaultModel := ui.NewSignal("")
	defaultThinking := ui.NewSignal("off")
	defaultProvider := ui.NewSignal("")
	defaultProtocol := ui.NewSignal("")
	defaultBaseURL := ui.NewSignal("")
	defaultCredential := ui.NewSignal("")
	discoverSelected := ui.NewSignalFunc(map[string]bool(nil), nil)

	defaultsDirty := ui.NewMemo(func() bool {
		cfg := configSnap.Get().Config
		wantThink := strings.TrimSpace(cfg.ThinkingLevel)
		if wantThink == "" {
			wantThink = "off"
		}
		gotThink := strings.TrimSpace(defaultThinking.Get())
		if gotThink == "" {
			gotThink = "off"
		}
		return strings.TrimSpace(defaultModel.Get()) != strings.TrimSpace(cfg.Model) ||
			gotThink != wantThink ||
			strings.TrimSpace(defaultProvider.Get()) != strings.TrimSpace(cfg.Provider) ||
			strings.TrimSpace(defaultProtocol.Get()) != strings.TrimSpace(cfg.Protocol) ||
			strings.TrimSpace(defaultBaseURL.Get()) != strings.TrimSpace(cfg.BaseURL) ||
			strings.TrimSpace(defaultCredential.Get()) != strings.TrimSpace(cfg.Credential)
	})

	discoverSelectedCount := ui.NewMemo(func() int {
		n := 0
		for _, v := range discoverSelected.Get() {
			if v {
				n++
			}
		}
		return n
	})

	defaultModelOptions := ui.NewMemoFunc(func() []string {
		seen := make(map[string]bool)
		var out []string
		add := func(id string) {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				return
			}
			seen[id] = true
			out = append(out, id)
		}
		for _, m := range models.Get() {
			add(m.ID)
		}
		if cat := configSnap.Get().Catalog; cat != nil {
			for _, m := range cat.List(config.ModelFilter{}) {
				add(m.ID)
			}
		}
		add(defaultModel.Get())
		return out
	}, func(a, b []string) bool {
		return slices.Equal(a, b)
	})

	return &SettingsState{
		ActiveTab:             ui.NewSignal(SettingsGeneral),
		Loading:               ui.NewSignal(false),
		Saving:                ui.NewSignal(false),
		ErrorMsg:              ui.NewSignal(""),
		NoticeMsg:             ui.NewSignal(""),
		ActiveCwd:             ui.NewSignal(""),
		ConfigSnap:            configSnap,
		Models:                models,
		Diagnostics:           ui.NewSignalFunc([]config.Diagnostic(nil), nil),
		DefaultModel:          defaultModel,
		DefaultThinking:       defaultThinking,
		DefaultProvider:       defaultProvider,
		DefaultProtocol:       defaultProtocol,
		DefaultBaseURL:        defaultBaseURL,
		DefaultCredential:     defaultCredential,
		DefaultModelOptions:   defaultModelOptions,
		DefaultsDirty:         defaultsDirty,
		DefaultsReady:         ui.NewSignal(false),
		conflicts:             ui.NewSignal([6]bool{}),
		EditingModel:          ui.NewSignal[*ModelDraft](nil),
		DiscoverOpen:          ui.NewSignal(false),
		Discovering:           ui.NewSignal(false),
		DiscoverProvider:      ui.NewSignal("openrouter"),
		DiscoverBaseURL:       ui.NewSignal("https://openrouter.ai/api/v1"),
		DiscoverProtocol:      ui.NewSignal("openai"),
		DiscoverCredential:    ui.NewSignal(""),
		Discovered:            ui.NewSignalFunc([]config.ModelEntry(nil), nil),
		DiscoverSelected:      discoverSelected,
		DiscoverSelectedCount: discoverSelectedCount,
		DiscoverError:         ui.NewSignal(""),
		CredOverview:          ui.NewSignalFunc(settings.CredentialOverview{}, nil),
		CredModal:             ui.NewSignal[*CredentialDraft](nil),
		PendingBindRetry:      ui.NewSignal[*CredentialBindRetry](nil),
		TrustedDirs:           ui.NewSignalFunc([]trust.Entry(nil), nil),
		TrustPending:          ui.NewSignalFunc(map[string]bool(nil), nil),
		TrustRevokedNotice:    ui.NewSignal(""),
		PendingLeave:          ui.NewSignal(false),
		Extensions:            ui.NewSignalFunc(settings.ExtensionsSnapshot{}, nil),
		ExtSubTab:             ui.NewSignal(0),
		SelectedSkill:         ui.NewSignal[*config.SkillDetail](nil),
		LoadingSkill:          ui.NewSignal(false),
		SelectedTemplate:      ui.NewSignal[*TemplatePreview](nil),
		LoadingTemplate:       ui.NewSignal(false),
		ProbedPlugins:         ui.NewSignalFunc(map[string]config.PluginDetail(nil), nil),
		ProbingPlugin:         ui.NewSignal(""),
		svc:                   svc,
		baseCtx:               baseCtx,
		baseCancel:            baseCancel,
		probeCancelByID:       make(map[string]context.CancelFunc),
		trustPendingCnts:      make(map[string]int),
	}
}

// Bind records the UI context for posting background completions.
func (s *SettingsState) Bind(c *ui.Context) {
	if c == nil || s.disposed.Load() {
		return
	}
	s.mu.Lock()
	s.ctx = c
	s.mu.Unlock()
}

// Dispose cancels pending operations and wipes any active secret input signal.
func (s *SettingsState) Dispose() {
	if !s.disposed.CompareAndSwap(false, true) {
		return
	}
	s.wipeCredentialDraft(s.CredModal.Peek())
	s.baseCancel()
	s.mu.Lock()
	if s.discoverCancel != nil {
		s.discoverCancel()
		s.discoverCancel = nil
	}
	for k, cancel := range s.probeCancelByID {
		cancel()
		delete(s.probeCancelByID, k)
	}
	s.ctx = nil
	s.mu.Unlock()
}

// RefreshAll reloads config, credentials, trust list, and extensions off the UI thread.
func (s *SettingsState) RefreshAll(activeCwd string) {
	if s.disposed.Load() || s.svc == nil {
		return
	}
	trimmedCwd := strings.TrimSpace(activeCwd)
	if trimmedCwd != s.ActiveCwd.Peek() {
		// Clear project-specific previews before the new scan can complete.
		s.skillGen.Add(1)
		s.tplGen.Add(1)
		s.extEpoch.Add(1)
		s.SelectedSkill.Set(nil)
		s.SelectedTemplate.Set(nil)
		s.LoadingSkill.Set(false)
		s.LoadingTemplate.Set(false)
		s.Extensions.Set(settings.ExtensionsSnapshot{ActiveCwd: trimmedCwd})
		s.ProbedPlugins.Set(nil)
	}
	s.ActiveCwd.Set(trimmedCwd)
	gen := s.refreshGen.Add(1)
	startCfg := s.configEpoch.Load()
	startCred := s.credEpoch.Load()
	startTrust := s.trustEpoch.Add(1)
	startExt := s.extEpoch.Load()
	s.Loading.Set(true)
	s.ErrorMsg.Set("")

	go func() {
		cfgSnap, cfgErr := s.svc.Load()
		credOv, credErr := s.svc.CredentialOverview()
		dirs := s.svc.ListTrustedDirs()
		extSnap, extErr := s.svc.ListExtensions(trimmedCwd)

		s.postUI(func() {
			if s.refreshGen.Load() != gen {
				return
			}
			s.Loading.Set(false)
			var errs []string
			if cfgErr != nil {
				if s.configEpoch.Load() == startCfg {
					errs = append(errs, "读取配置失败："+cfgErr.Error())
				}
			} else if s.configEpoch.Load() == startCfg {
				s.applyConfigSnapshot(cfgSnap)
			}
			if credErr != nil {
				if s.credEpoch.Load() == startCred {
					errs = append(errs, "读取凭证状态失败："+credErr.Error())
				}
			} else if s.credEpoch.Load() == startCred {
				s.CredOverview.Set(credOv)
			}
			if s.trustEpoch.Load() == startTrust {
				s.TrustedDirs.Set(dirs)
			}
			if extErr != nil {
				if s.extEpoch.Load() == startExt {
					errs = append(errs, "扫描扩展资源失败："+extErr.Error())
				}
			} else if s.extEpoch.Load() == startExt && extSnap.ActiveCwd == s.ActiveCwd.Peek() {
				s.Extensions.Set(extSnap)
			}
			if len(errs) > 0 {
				s.ErrorMsg.Set(strings.Join(errs, "；"))
			}
		})
	}()
}

// ApplyExternalSnapshot synchronizes config signals when another caller or
// background save broadcasts a settings.ChangeEvent.
func (s *SettingsState) ApplyExternalSnapshot(snap settings.ConfigSnapshot) {
	if s.disposed.Load() {
		return
	}
	if s.applyConfigSnapshot(snap) {
		s.configEpoch.Add(1)
	}
}

func (s *SettingsState) applyConfigSnapshot(snap settings.ConfigSnapshot) bool {
	if snap.Revision > 0 && snap.Revision < s.lastConfigRev {
		return false
	}
	if snap.Revision > s.lastConfigRev {
		s.lastConfigRev = snap.Revision
	}
	s.mergeDefaults(snap.Config)
	s.ConfigSnap.Set(snap)
	s.DefaultsReady.Set(true)
	s.Models.Set(slices.Clone(snap.Config.Models))
	s.Diagnostics.Set(slices.Clone(snap.Diagnostics))
	return true
}

// RequestLeave triggers the unsaved-defaults dialog when DefaultsDirty is true,
// storing fn to run only after the user explicitly discards or successfully saves.
// Returns true if leaving was intercepted, false if caller may proceed immediately.
func (s *SettingsState) RequestLeave(fn func()) bool {
	if s == nil || !s.DefaultsDirty.Peek() {
		return false
	}
	s.mu.Lock()
	s.leaveFn = fn
	s.leaveSeq.Add(1)
	s.mu.Unlock()
	s.PendingLeave.Set(true)
	return true
}

// LeaveSeq returns the monotonic sequence number of the latest external leave intent.
func (s *SettingsState) LeaveSeq() uint64 {
	if s == nil {
		return 0
	}
	return s.leaveSeq.Load()
}

// TakeLeaveAction retrieves and clears the queued leave callback.
func (s *SettingsState) TakeLeaveAction() func() {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	fn := s.leaveFn
	s.leaveFn = nil
	s.mu.Unlock()
	s.PendingLeave.Set(false)
	return fn
}

// ClearLeaveAction cancels any queued leave callback.
func (s *SettingsState) ClearLeaveAction() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.leaveFn = nil
	s.mu.Unlock()
	s.PendingLeave.Set(false)
}

// DiscardDefaults reverts unsaved top-level default edits back to the last
// loaded ConfigSnapshot.
func (s *SettingsState) DiscardDefaults() {
	if s.disposed.Load() {
		return
	}
	saved := savedDefaults(s.ConfigSnap.Peek().Config)
	for i, field := range s.defaultFields() {
		field.Set(saved[i])
	}
	s.conflicts.Set([6]bool{})
}

// ClearDiscoveredResults immediately invalidates stale discovery results,
// advances discoverGen, and cancels any in-flight discovery request when the
// target provider, endpoint, protocol, or credential reference changes.
func (s *SettingsState) ClearDiscoveredResults() {
	if s.disposed.Load() {
		return
	}
	s.discoverGen.Add(1)
	s.mu.Lock()
	cancel := s.discoverCancel
	s.discoverCancel = nil
	s.discoverCancelGen = 0
	s.discoverReqKey = ""
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.Discovering.Set(false)
	s.Discovered.Set(nil)
	s.DiscoverSelected.Set(map[string]bool{})
	s.DiscoverError.Set("")
}

func (s *SettingsState) currentDiscoverKey() string {
	return strings.TrimSpace(s.DiscoverProvider.Peek()) + "\x00" +
		strings.TrimSpace(s.DiscoverBaseURL.Peek()) + "\x00" +
		strings.TrimSpace(s.DiscoverProtocol.Peek()) + "\x00" +
		strings.TrimSpace(s.DiscoverCredential.Peek())
}

// SaveDefaults validates and persists top-level default connection/model fields.
func (s *SettingsState) SaveDefaults() {
	s.SaveDefaultsWithDone(nil)
}

// SaveDefaultsWithDone persists top-level default fields and reports actual
// success/failure via onDone on the UI thread (calling onDone(false) immediately
// if another save is already in progress).
func (s *SettingsState) SaveDefaultsWithDone(onDone func(ok bool)) {
	if s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		if onDone != nil {
			onDone(false)
		}
		return
	}
	if !s.DefaultsReady.Peek() || s.ConflictNames() != "" {
		if !s.DefaultsReady.Peek() {
			s.ErrorMsg.Set("请等待配置读取成功后再保存，读取失败时请刷新。")
		}
		if onDone != nil {
			onDone(false)
		}
		return
	}
	cfg := config.Config{
		Model:         strings.TrimSpace(s.DefaultModel.Peek()),
		ThinkingLevel: strings.TrimSpace(s.DefaultThinking.Peek()),
		Provider:      strings.TrimSpace(s.DefaultProvider.Peek()),
		Protocol:      strings.TrimSpace(s.DefaultProtocol.Peek()),
		BaseURL:       strings.TrimSpace(s.DefaultBaseURL.Peek()),
		Credential:    strings.TrimSpace(s.DefaultCredential.Peek()),
	}
	s.runConfigSave("已保存默认设置", true, func() (settings.ConfigSnapshot, error) {
		return s.svc.SaveConfig(cfg)
	}, onDone)
}

// SetDefaultModel sets the active default model and provider.
func (s *SettingsState) SetDefaultModel(modelID, provider string) {
	if s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	s.runConfigSave("已设为默认模型："+modelID, false, func() (settings.ConfigSnapshot, error) {
		return s.svc.SetDefaultModel(modelID, provider)
	}, nil)
}

// DeleteModel removes a [[models]] entry.
func (s *SettingsState) DeleteModel(provider, id string) {
	if s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	s.runConfigSave("已删除模型："+id, false, func() (settings.ConfigSnapshot, error) {
		return s.svc.DeleteModel(provider, id)
	}, nil)
}

// OpenAddModelDialog initializes an empty ModelDraft modal.
func (s *SettingsState) OpenAddModelDialog() {
	s.EditingModel.Set(newModelDraft(false, config.ModelEntry{}))
}

// OpenEditModelDialog initializes a ModelDraft modal pre-populated from entry.
func (s *SettingsState) OpenEditModelDialog(entry config.ModelEntry) {
	s.EditingModel.Set(newModelDraft(true, entry))
}

// CloseModelDialog dismisses the model edit dialog.
func (s *SettingsState) CloseModelDialog() {
	s.EditingModel.Set(nil)
}

// SaveModelDraft validates and persists the active ModelDraft.
func (s *SettingsState) SaveModelDraft() {
	draft := s.EditingModel.Peek()
	if draft == nil || s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	entry, err := draft.ToModelEntry()
	if err != nil {
		draft.ErrorMsg.Set(err.Error())
		return
	}
	draft.ErrorMsg.Set("")
	isEdit := draft.IsEdit
	origProv := draft.OrigProvider
	origID := draft.OrigID

	s.Saving.Set(true)
	s.ErrorMsg.Set("")
	s.NoticeMsg.Set("")
	go func() {
		var (
			snap settings.ConfigSnapshot
			err  error
		)
		if isEdit {
			snap, err = s.svc.ReplaceModel(origProv, origID, entry)
		} else {
			snap, err = s.svc.UpsertModel(entry)
		}
		s.postUI(func() {
			s.Saving.Set(false)
			if len(snap.Diagnostics) > 0 {
				s.Diagnostics.Set(slices.Clone(snap.Diagnostics))
			}
			if err != nil {
				msg := "保存模型失败：" + err.Error()
				if cur := s.EditingModel.Peek(); cur == draft {
					cur.ErrorMsg.Set(msg)
				}
				s.ErrorMsg.Set(msg)
				return
			}
			if s.applyConfigSnapshot(snap) {
				s.configEpoch.Add(1)
			}
			s.EditingModel.Set(nil)
			s.setNotice("已保存模型：" + entry.ID)
		})
	}()
}

// OpenDiscoverDialog opens the online/local model discovery dialog.
func (s *SettingsState) OpenDiscoverDialog() {
	s.DiscoverError.Set("")
	s.DiscoverOpen.Set(true)
}

// CloseDiscoverDialog closes the discovery dialog and cancels any in-flight request.
func (s *SettingsState) CloseDiscoverDialog() {
	s.discoverGen.Add(1)
	s.mu.Lock()
	if s.discoverCancel != nil {
		s.discoverCancel()
		s.discoverCancel = nil
		s.discoverCancelGen = 0
	}
	s.mu.Unlock()
	s.Discovering.Set(false)
	s.DiscoverOpen.Set(false)
}

// ApplyDiscoverPreset populates endpoint defaults for common providers.
func (s *SettingsState) ApplyDiscoverPreset(preset string) {
	switch preset {
	case "OpenRouter":
		s.DiscoverProvider.Set("openrouter")
		s.DiscoverBaseURL.Set("https://openrouter.ai/api/v1")
		s.DiscoverProtocol.Set("openai")
	case "Ollama":
		s.DiscoverProvider.Set("ollama")
		s.DiscoverBaseURL.Set("http://localhost:11434/v1")
		s.DiscoverProtocol.Set("openai")
	case "llama.cpp":
		s.DiscoverProvider.Set("llamacpp")
		s.DiscoverBaseURL.Set("http://localhost:8080/v1")
		s.DiscoverProtocol.Set("openai")
	}
}

// RunDiscoverModels fetches available models off the UI thread with a 15s timeout.
func (s *SettingsState) RunDiscoverModels() {
	if s.disposed.Load() || s.svc == nil || s.Discovering.Peek() {
		return
	}
	req := config.DiscoverRequest{
		Provider:   strings.TrimSpace(s.DiscoverProvider.Peek()),
		BaseURL:    strings.TrimSpace(s.DiscoverBaseURL.Peek()),
		Protocol:   strings.TrimSpace(s.DiscoverProtocol.Peek()),
		Credential: strings.TrimSpace(s.DiscoverCredential.Peek()),
	}
	reqKey := s.currentDiscoverKey()
	gen := s.discoverGen.Add(1)
	ctx, cancel := context.WithTimeout(s.baseCtx, discoverTimeout)
	s.mu.Lock()
	if s.discoverCancel != nil {
		s.discoverCancel()
	}
	s.discoverCancel = cancel
	s.discoverCancelGen = gen
	s.discoverReqKey = reqKey
	s.mu.Unlock()

	s.Discovering.Set(true)
	s.DiscoverError.Set("")
	s.Discovered.Set(nil)
	s.DiscoverSelected.Set(map[string]bool{})

	go func() {
		defer cancel()
		found, err := s.svc.DiscoverModels(ctx, req)
		s.postUI(func() {
			if s.discoverGen.Load() != gen {
				return
			}
			if s.currentDiscoverKey() != reqKey {
				return
			}
			s.mu.Lock()
			if s.discoverCancelGen == gen {
				s.discoverCancel = nil
				s.discoverCancelGen = 0
			}
			s.mu.Unlock()
			s.Discovering.Set(false)
			if err != nil {
				s.DiscoverError.Set("拉取模型失败：" + err.Error())
				return
			}
			s.Discovered.Set(found)
		})
	}()
}

// ToggleDiscoveredModel toggles selection state for one discovered model key.
func (s *SettingsState) ToggleDiscoveredModel(key string, checked bool) {
	cur := maps.Clone(s.DiscoverSelected.Peek())
	if cur == nil {
		cur = make(map[string]bool)
	}
	if checked {
		cur[key] = true
	} else {
		delete(cur, key)
	}
	s.DiscoverSelected.Set(cur)
}

// SelectAllDiscovered toggles selection of all discovered rows.
func (s *SettingsState) SelectAllDiscovered(selected bool) {
	if !selected {
		s.DiscoverSelected.Set(map[string]bool{})
		return
	}
	next := make(map[string]bool)
	for _, m := range s.Discovered.Peek() {
		next[DiscoveredKey(m)] = true
	}
	s.DiscoverSelected.Set(next)
}

// ImportSelectedModels writes all checked discovered models into [[models]]
// only if they still match the active discovery connection configuration.
func (s *SettingsState) ImportSelectedModels() {
	if s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	s.mu.Lock()
	reqKey := s.discoverReqKey
	s.mu.Unlock()
	if reqKey != "" && reqKey != s.currentDiscoverKey() {
		s.ClearDiscoveredResults()
		s.DiscoverError.Set("连接配置已变更，请重新拉取模型后再导入。")
		return
	}
	sel := s.DiscoverSelected.Peek()
	var chosen []config.ModelEntry
	for _, m := range s.Discovered.Peek() {
		if sel[DiscoveredKey(m)] {
			chosen = append(chosen, m)
		}
	}
	if len(chosen) == 0 {
		s.DiscoverError.Set("请先勾选至少一个模型")
		return
	}
	s.Saving.Set(true)
	s.DiscoverError.Set("")
	go func() {
		snap, err := s.svc.ImportDiscoveredModels(chosen)
		s.postUI(func() {
			s.Saving.Set(false)
			if len(snap.Diagnostics) > 0 {
				s.Diagnostics.Set(slices.Clone(snap.Diagnostics))
			}
			if err != nil {
				s.DiscoverError.Set("导入失败：" + err.Error())
				return
			}
			if s.applyConfigSnapshot(snap) {
				s.configEpoch.Add(1)
			}
			s.CloseDiscoverDialog()
			s.setNotice(fmt.Sprintf("已导入 %d 个模型", len(chosen)))
		})
	}()
}

// OpenAddCredentialDialog opens the credential modal for adding or updating name.
func (s *SettingsState) OpenAddCredentialDialog(name string, isEdit bool) {
	s.wipeCredentialDraft(s.CredModal.Peek())
	draft := &CredentialDraft{
		Name:        ui.NewSignal(strings.TrimSpace(name)),
		IsEdit:      isEdit,
		Mode:        ui.NewSignal(CredModeLiteral),
		SecretInput: ui.NewSignal(""),
		MaskSecret:  ui.NewSignal(true),
		ErrorMsg:    ui.NewSignal(""),
	}
	s.CredModal.Set(draft)
}

// OpenBindProviderCredentialDialog opens the credential modal configured to
// create a named credential and explicitly bind it to provider.
func (s *SettingsState) OpenBindProviderCredentialDialog(provider string) {
	s.wipeCredentialDraft(s.CredModal.Peek())
	prov := strings.TrimSpace(provider)
	draft := &CredentialDraft{
		Name:         ui.NewSignal(prov),
		BindProvider: prov,
		IsEdit:       false,
		Mode:         ui.NewSignal(CredModeLiteral),
		SecretInput:  ui.NewSignal(""),
		MaskSecret:   ui.NewSignal(true),
		ErrorMsg:     ui.NewSignal(""),
	}
	s.CredModal.Set(draft)
}

// CloseCredentialModal wipes SecretInput immediately and closes the modal.
func (s *SettingsState) CloseCredentialModal() {
	s.wipeCredentialDraft(s.CredModal.Peek())
	s.CredModal.Set(nil)
}

func (s *SettingsState) wipeCredentialDraft(draft *CredentialDraft) {
	if draft != nil && draft.SecretInput != nil {
		draft.SecretInput.Set("")
	}
}

// SaveCredential formats the secret according to Mode, wipes SecretInput
// immediately, saves off the UI thread, and refreshes credential overview.
func (s *SettingsState) SaveCredential() {
	draft := s.CredModal.Peek()
	if draft == nil || s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	name := strings.TrimSpace(draft.Name.Peek())
	rawVal := draft.SecretInput.Peek()
	trimmedVal := strings.TrimSpace(rawVal)
	if name == "" {
		draft.ErrorMsg.Set("凭证名称不能为空")
		return
	}
	if trimmedVal == "" {
		draft.ErrorMsg.Set("凭证内容不能为空")
		return
	}

	var stored string
	switch draft.Mode.Peek() {
	case CredModeEnv:
		if strings.HasPrefix(trimmedVal, "env:") {
			stored = trimmedVal
		} else {
			stored = "env:" + trimmedVal
		}
	case CredModeCommand:
		if strings.HasPrefix(trimmedVal, "!") {
			stored = trimmedVal
		} else {
			stored = "!" + trimmedVal
		}
	default:
		stored = trimmedVal
	}

	// Wipe UI memory signal immediately before launching background save.
	bindProvider := strings.TrimSpace(draft.BindProvider)
	draft.SecretInput.Set("")
	draft.ErrorMsg.Set("")
	s.Saving.Set(true)
	s.ErrorMsg.Set("")

	go func() {
		err := s.svc.SetCredential(name, stored)
		var (
			snap    settings.ConfigSnapshot
			bound   bool
			bindErr error
			ov      settings.CredentialOverview
			ovErr   error
		)
		if err == nil {
			if bindProvider != "" {
				snap, bound, bindErr = s.svc.BindProviderCredential(bindProvider, name)
			}
			ov, ovErr = s.svc.CredentialOverview()
		}
		s.postUI(func() {
			s.Saving.Set(false)
			s.wipeCredentialDraft(draft)
			if err != nil {
				msg := "保存凭证失败：" + err.Error()
				if cur := s.CredModal.Peek(); cur == draft {
					cur.ErrorMsg.Set(msg)
				}
				s.ErrorMsg.Set(msg)
				return
			}
			s.credEpoch.Add(1)
			if bindProvider != "" && bindErr == nil {
				if s.applyConfigSnapshot(snap) {
					s.configEpoch.Add(1)
				}
			}
			s.CredModal.Set(nil)
			if ovErr == nil {
				s.CredOverview.Set(ov)
			}
			switch {
			case bindProvider != "" && bindErr != nil:
				s.PendingBindRetry.Set(&CredentialBindRetry{Provider: bindProvider, CredName: name})
				s.ErrorMsg.Set("凭证已保存，但绑定 Provider 失败：" + bindErr.Error())
			case bindProvider != "" && bound:
				s.PendingBindRetry.Set(nil)
				s.setNotice("已保存并绑定 Provider " + bindProvider + " 凭证：" + name)
			case bindProvider != "" && !bound:
				s.PendingBindRetry.Set(nil)
				s.setNotice("已保存命名凭证 " + name + "；当前默认 Provider 为其他服务商，请在模型配置中将 Credential 设为 " + name + " 完成绑定")
			default:
				s.setNotice("已保存凭证：" + name)
			}
		})
	}()
}

// DeleteCredential removes a named credential and refreshes status overview.
func (s *SettingsState) DeleteCredential(name string) {
	if s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	s.Saving.Set(true)
	s.ErrorMsg.Set("")
	go func() {
		err := s.svc.DeleteCredential(name)
		var ov settings.CredentialOverview
		var ovErr error
		if err == nil {
			ov, ovErr = s.svc.CredentialOverview()
		}
		s.postUI(func() {
			s.Saving.Set(false)
			if err != nil {
				s.ErrorMsg.Set("删除凭证失败：" + err.Error())
				return
			}
			s.credEpoch.Add(1)
			if ovErr == nil {
				s.CredOverview.Set(ov)
			}
			s.setNotice("已删除凭证：" + name)
		})
	}()
}

// ClearInlineAPIKey removes legacy top-level api_key from config.toml.
func (s *SettingsState) ClearInlineAPIKey() {
	if s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	s.Saving.Set(true)
	s.ErrorMsg.Set("")
	go func() {
		snap, err := s.svc.ClearInlineAPIKey()
		var ov settings.CredentialOverview
		var ovErr error
		if err == nil {
			ov, ovErr = s.svc.CredentialOverview()
		}
		s.postUI(func() {
			s.Saving.Set(false)
			if err != nil {
				s.ErrorMsg.Set("移除内联 api_key 失败：" + err.Error())
				return
			}
			if s.applyConfigSnapshot(snap) {
				s.configEpoch.Add(1)
			}
			s.credEpoch.Add(1)
			if ovErr == nil {
				s.CredOverview.Set(ov)
			}
			s.setNotice("已移除 config.toml 中的顶层 api_key")
		})
	}()
}

// RetryBindProviderCredential retries only BindProviderCredential for a
// credential that already succeeded saving, without asking for the secret again.
func (s *SettingsState) RetryBindProviderCredential() {
	pending := s.PendingBindRetry.Peek()
	if pending == nil || s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	s.Saving.Set(true)
	s.ErrorMsg.Set("")
	prov, name := pending.Provider, pending.CredName
	go func() {
		snap, bound, bindErr := s.svc.BindProviderCredential(prov, name)
		ov, ovErr := s.svc.CredentialOverview()
		s.postUI(func() {
			s.Saving.Set(false)
			if bindErr != nil {
				s.ErrorMsg.Set("重试绑定 Provider 失败：" + bindErr.Error())
				return
			}
			s.PendingBindRetry.Set(nil)
			if s.applyConfigSnapshot(snap) {
				s.configEpoch.Add(1)
			}
			if ovErr == nil {
				s.CredOverview.Set(ov)
			}
			if bound {
				s.setNotice("已绑定 Provider " + prov + " 凭证：" + name)
			} else {
				s.setNotice("未找到需更新绑定的 Provider " + prov + " 配置项")
			}
		})
	}()
}

// RefreshTrust only reads the shared manager, preserving all editor drafts.
// A newer request or local mutation invalidates any older result.
func (s *SettingsState) RefreshTrust() {
	if s.disposed.Load() || s.svc == nil {
		return
	}
	if len(s.TrustPending.Peek()) != 0 {
		s.trustRefreshPending = true
		return
	}
	epoch := s.trustEpoch.Add(1)
	go func() {
		dirs := s.svc.ListTrustedDirs()
		s.postUI(func() {
			if s.trustEpoch.Load() != epoch || slices.Equal(dirs, s.TrustedDirs.Peek()) {
				return
			}
			cwd := s.ActiveCwd.Peek()
			wasTrusted := isDirTrustedInList(s.TrustedDirs.Peek(), cwd)
			s.TrustedDirs.Set(dirs)
			for _, entry := range dirs {
				if entry.Decision == trust.Trusted && strings.HasPrefix(s.TrustRevokedNotice.Peek(), "目录 "+entry.Path+" ") {
					s.TrustRevokedNotice.Set("")
				}
			}
			if wasTrusted != isDirTrustedInList(dirs, cwd) {
				s.RefreshExtensions(cwd)
			}
		})
	}()
}

// SetDirectoryTrust serializes rapid grant-then-revoke actions.
func (s *SettingsState) SetDirectoryTrust(dir string, dec trust.Decision) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" || s.disposed.Load() || s.svc == nil {
		return
	}
	s.enqueueTrustOp(trustOp{
		dir:       trimmed,
		dec:       dec,
		activeCwd: s.ActiveCwd.Peek(),
	})
}

// ForgetDirectoryTrust enqueues a serialized trust removal for dir.
func (s *SettingsState) ForgetDirectoryTrust(dir string) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" || s.disposed.Load() || s.svc == nil {
		return
	}
	s.enqueueTrustOp(trustOp{
		dir:       trimmed,
		forget:    true,
		activeCwd: s.ActiveCwd.Peek(),
	})
}

func isDirTrustedInList(dirs []trust.Entry, dir string) bool {
	for _, e := range dirs {
		if e.Path == dir && e.Decision == trust.Trusted {
			return true
		}
	}
	return false
}

func (s *SettingsState) enqueueTrustOp(op trustOp) {
	s.trustEpoch.Add(1)
	s.extEpoch.Add(1)

	s.trustMu.Lock()
	s.trustPendingCnts[op.dir]++
	snapshot := make(map[string]bool, len(s.trustPendingCnts))
	for k, v := range s.trustPendingCnts {
		if v > 0 {
			snapshot[k] = true
		}
	}
	s.trustQ = append(s.trustQ, op)
	shouldStart := !s.trustRunning
	if shouldStart {
		s.trustRunning = true
	}
	s.trustMu.Unlock()

	s.TrustPending.Set(snapshot)
	if shouldStart {
		go s.drainTrustQueue()
	}
}

func (s *SettingsState) drainTrustQueue() {
	for {
		s.trustMu.Lock()
		if len(s.trustQ) == 0 || s.disposed.Load() {
			s.trustQ = nil
			s.trustRunning = false
			s.trustMu.Unlock()
			return
		}
		op := s.trustQ[0]
		s.trustQ = s.trustQ[1:]
		s.trustMu.Unlock()

		beforeDirs := s.svc.ListTrustedDirs()
		wasTrusted := isDirTrustedInList(beforeDirs, op.dir)
		var err error
		if op.forget {
			err = s.svc.ForgetDirectoryTrust(op.dir)
		} else {
			err = s.svc.SetDirectoryTrust(op.dir, op.dec)
		}
		dirs := s.svc.ListTrustedDirs()
		nowTrusted := isDirTrustedInList(dirs, op.dir)
		extEpoch := s.extEpoch.Add(1)
		extSnap, extErr := s.svc.ListExtensions(op.activeCwd)

		s.trustMu.Lock()
		s.trustPendingCnts[op.dir]--
		if s.trustPendingCnts[op.dir] <= 0 {
			delete(s.trustPendingCnts, op.dir)
		}
		pendingSnap := make(map[string]bool, len(s.trustPendingCnts))
		for k, v := range s.trustPendingCnts {
			if v > 0 {
				pendingSnap[k] = true
			}
		}
		s.trustMu.Unlock()

		s.postUI(func() {
			s.trustEpoch.Add(1)
			s.TrustPending.Set(pendingSnap)
			if len(pendingSnap) == 0 && s.trustRefreshPending {
				s.trustRefreshPending = false
				s.RefreshTrust()
			}
			s.TrustedDirs.Set(dirs)
			if err != nil {
				if op.forget {
					s.ErrorMsg.Set("移除目录信任失败：" + err.Error())
				} else {
					s.ErrorMsg.Set("更新目录信任失败：" + err.Error())
				}
				if strings.Contains(s.TrustRevokedNotice.Peek(), op.dir) {
					s.TrustRevokedNotice.Set("")
				}
			} else if nowTrusted {
				if strings.Contains(s.TrustRevokedNotice.Peek(), op.dir) {
					s.TrustRevokedNotice.Set("")
				}
			} else if wasTrusted && (op.forget || op.dec != trust.Trusted) {
				action := "已撤销"
				if op.forget {
					action = "记录已移除"
				}
				s.TrustRevokedNotice.Set("目录 " + op.dir + " 信任" + action + "，已授予的会话权限可能仍然有效。如需终止当前实例权限，请先中止相关任务、确认目录不再受信任、保存草稿并完全退出重启应用。")
			}
			if extErr == nil && s.extEpoch.Load() == extEpoch && extSnap.ActiveCwd == s.ActiveCwd.Peek() {
				s.Extensions.Set(extSnap)
			}
		})
	}
}

// RefreshExtensions rescans skills, templates, and plugins for activeCwd.
func (s *SettingsState) RefreshExtensions(activeCwd string) {
	if s.disposed.Load() || s.svc == nil {
		return
	}
	cwd := strings.TrimSpace(activeCwd)
	s.ActiveCwd.Set(cwd)
	gen := s.extEpoch.Add(1)
	go func() {
		extSnap, err := s.svc.ListExtensions(cwd)
		s.postUI(func() {
			if s.extEpoch.Load() != gen {
				return
			}
			if err != nil {
				if cwd == s.ActiveCwd.Peek() {
					s.ErrorMsg.Set("扫描扩展资源失败：" + err.Error())
				}
				return
			}
			if extSnap.ActiveCwd != s.ActiveCwd.Peek() {
				return
			}
			s.Extensions.Set(extSnap)
		})
	}()
}

// LoadSkillDetail lazily loads SKILL.md markdown body for preview.
func (s *SettingsState) LoadSkillDetail(skillPath string) {
	if s.disposed.Load() || s.svc == nil || strings.TrimSpace(skillPath) == "" {
		return
	}
	gen := s.skillGen.Add(1)
	s.LoadingSkill.Set(true)
	go func() {
		detail, err := s.svc.LoadSkillDetail(skillPath)
		s.postUI(func() {
			if s.skillGen.Load() != gen {
				return
			}
			s.LoadingSkill.Set(false)
			if err != nil {
				s.ErrorMsg.Set("加载 Skill 失败：" + err.Error())
				return
			}
			s.SelectedSkill.Set(&detail)
		})
	}()
}

// LoadTemplateBody lazily loads a prompt template body for preview.
func (s *SettingsState) LoadTemplateBody(summary config.TemplateSummary) {
	if s.disposed.Load() || s.svc == nil || strings.TrimSpace(summary.Path) == "" {
		return
	}
	gen := s.tplGen.Add(1)
	s.LoadingTemplate.Set(true)
	go func() {
		body, err := s.svc.LoadTemplateBody(summary.Path)
		s.postUI(func() {
			if s.tplGen.Load() != gen {
				return
			}
			s.LoadingTemplate.Set(false)
			if err != nil {
				s.ErrorMsg.Set("加载模板失败：" + err.Error())
				return
			}
			s.SelectedTemplate.Set(&TemplatePreview{Summary: summary, Body: body})
		})
	}()
}

// SetPluginEnabled toggles a plugin's enabled state in Config.DisabledPlugins.
func (s *SettingsState) SetPluginEnabled(plugin config.PluginSummary, enabled bool) {
	if s.disposed.Load() || s.svc == nil || s.Saving.Peek() {
		return
	}
	target := strings.TrimSpace(plugin.Name)
	if target == "" {
		target = strings.TrimSpace(plugin.Path)
	}
	cwd := s.ActiveCwd.Peek()
	extGen := s.extEpoch.Add(1)
	s.Saving.Set(true)
	s.ErrorMsg.Set("")
	go func() {
		snap, err := s.svc.SetPluginEnabled(target, enabled)
		var extSnap settings.ExtensionsSnapshot
		var extErr error
		if err == nil {
			extSnap, extErr = s.svc.ListExtensions(cwd)
		}
		s.postUI(func() {
			s.Saving.Set(false)
			if err != nil {
				s.ErrorMsg.Set("更新插件状态失败：" + err.Error())
				return
			}
			if s.applyConfigSnapshot(snap) {
				s.configEpoch.Add(1)
			}
			if extErr == nil && s.extEpoch.Load() == extGen && extSnap.ActiveCwd == s.ActiveCwd.Peek() {
				s.Extensions.Set(extSnap)
			}
		})
	}()
}

// ProbePlugin inspects a plugin manifest with a 5s bounded timeout.
func (s *SettingsState) ProbePlugin(pluginPath string) {
	if s.disposed.Load() || s.svc == nil || strings.TrimSpace(pluginPath) == "" {
		return
	}
	if s.ProbingPlugin.Peek() != "" {
		return
	}
	ctx, cancel := context.WithTimeout(s.baseCtx, probeTimeout)
	s.mu.Lock()
	if prev := s.probeCancelByID[pluginPath]; prev != nil {
		prev()
	}
	s.probeCancelByID[pluginPath] = cancel
	s.mu.Unlock()

	gen := s.refreshGen.Load()
	s.ProbingPlugin.Set(pluginPath)
	s.ErrorMsg.Set("")
	go func() {
		defer cancel()
		detail, err := s.svc.ProbePlugin(ctx, pluginPath)
		s.postUI(func() {
			s.mu.Lock()
			delete(s.probeCancelByID, pluginPath)
			s.mu.Unlock()
			if s.ProbingPlugin.Peek() == pluginPath {
				s.ProbingPlugin.Set("")
			}
			if gen != s.refreshGen.Load() {
				return
			}
			if err != nil {
				s.ErrorMsg.Set("探测插件失败：" + err.Error())
				return
			}
			next := maps.Clone(s.ProbedPlugins.Peek())
			if next == nil {
				next = make(map[string]config.PluginDetail)
			}
			next[pluginPath] = detail
			s.ProbedPlugins.Set(next)
		})
	}()
}

func (s *SettingsState) runConfigSave(okMsg string, savesDefaults bool, fn func() (settings.ConfigSnapshot, error), onDone func(ok bool)) {
	if savesDefaults {
		fields := s.defaultFields()
		var values [6]string
		for i, f := range fields {
			values[i] = strings.TrimSpace(f.Peek())
		}
		// A refresh started before this submission cannot describe its result.
		s.configEpoch.Add(1)
		s.submitted = &values
	}
	s.Saving.Set(true)
	s.ErrorMsg.Set("")
	s.NoticeMsg.Set("")
	go func() {
		snap, err := fn()
		s.postUI(func() {
			s.Saving.Set(false)
			if len(snap.Diagnostics) > 0 {
				s.Diagnostics.Set(slices.Clone(snap.Diagnostics))
			}
			if err != nil {
				s.submitted = nil
				s.ErrorMsg.Set("保存失败：" + err.Error())
				if onDone != nil {
					onDone(false)
				}
				return
			}
			applied := s.applyConfigSnapshot(snap)
			s.submitted = nil
			if applied {
				s.configEpoch.Add(1)
			}
			if applied && okMsg != "" {
				s.setNotice(okMsg)
			}
			if onDone != nil {
				onDone(applied && !s.DefaultsDirty.Peek())
			}
		})
	}()
}

func (s *SettingsState) setNotice(msg string) {
	s.NoticeMsg.Set(msg)
	s.mu.Lock()
	c := s.ctx
	s.mu.Unlock()
	if c != nil && msg != "" {
		c.Toast(msg)
	}
}

func (s *SettingsState) postUI(fn func()) {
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

// DiscoveredKey returns a stable key identifying a discovered model row.
func DiscoveredKey(m config.ModelEntry) string {
	return strings.ToLower(strings.TrimSpace(m.Provider)) + "\x00" + strings.TrimSpace(m.ID)
}

func newModelDraft(isEdit bool, entry config.ModelEntry) *ModelDraft {
	samplingMap := make(map[string]config.SamplingParams, len(entry.SamplingParamsByThinkingLevel))
	for k, v := range entry.SamplingParamsByThinkingLevel {
		samplingMap[k] = v
	}
	compMax := ""
	compRes := ""
	if entry.Compaction != nil {
		compMax = entry.Compaction.MaxContext.String()
		compRes = entry.Compaction.Reserved.String()
	}
	imgW, imgH, imgB := "", "", ""
	if entry.ImageLimits != nil {
		if entry.ImageLimits.MaxWidthPx > 0 {
			imgW = strconv.Itoa(entry.ImageLimits.MaxWidthPx)
		}
		if entry.ImageLimits.MaxHeightPx > 0 {
			imgH = strconv.Itoa(entry.ImageLimits.MaxHeightPx)
		}
		if entry.ImageLimits.MaxBytes > 0 {
			imgB = strconv.Itoa(entry.ImageLimits.MaxBytes)
		}
	}
	rankStr := ""
	if entry.Rank != 0 {
		rankStr = strconv.Itoa(entry.Rank)
	}
	d := &ModelDraft{
		IsEdit:               isEdit,
		OrigProvider:         strings.TrimSpace(entry.Provider),
		OrigID:               strings.TrimSpace(entry.ID),
		baseEntry:            cloneDraftModelEntry(entry),
		ID:                   ui.NewSignal(entry.ID),
		Label:                ui.NewSignal(entry.Label),
		Provider:             ui.NewSignal(entry.Provider),
		Protocol:             ui.NewSignal(entry.Protocol),
		BaseURL:              ui.NewSignal(entry.BaseURL),
		Credential:           ui.NewSignal(entry.Credential),
		ThinkingLevel:        ui.NewSignal(entry.ThinkingLevel),
		ContextWindow:        ui.NewSignal(entry.ContextWindow.String()),
		Rank:                 ui.NewSignal(rankStr),
		Badge:                ui.NewSignal(entry.Badge),
		Tags:                 ui.NewSignal(strings.Join(entry.Tags, ", ")),
		AdvancedOpen:         ui.NewSignal(false),
		SamplingLevel:        ui.NewSignal("medium"),
		SamplingTemp:         ui.NewSignal(""),
		SamplingTopP:         ui.NewSignal(""),
		SamplingMap:          ui.NewSignalFunc(samplingMap, nil),
		CompactionMaxContext: ui.NewSignal(compMax),
		CompactionReserved:   ui.NewSignal(compRes),
		ImageMaxWidth:        ui.NewSignal(imgW),
		ImageMaxHeight:       ui.NewSignal(imgH),
		ImageMaxBytes:        ui.NewSignal(imgB),
		ErrorMsg:             ui.NewSignal(""),
	}
	d.LoadSamplingLevelDraft("medium")
	return d
}

// ApplySamplingLevelDraft stores the current SamplingTemp/SamplingTopP inputs
// into SamplingMap under SamplingLevel (removing the key when both are empty).
func (d *ModelDraft) ApplySamplingLevelDraft() error {
	level := strings.TrimSpace(d.SamplingLevel.Peek())
	if level == "" {
		return fmt.Errorf("请先选择思考等级")
	}
	tempStr := strings.TrimSpace(d.SamplingTemp.Peek())
	topPStr := strings.TrimSpace(d.SamplingTopP.Peek())
	next := maps.Clone(d.SamplingMap.Peek())
	if next == nil {
		next = make(map[string]config.SamplingParams)
	}
	if tempStr == "" && topPStr == "" {
		delete(next, level)
		d.SamplingMap.Set(next)
		d.ErrorMsg.Set("")
		return nil
	}
	var sp config.SamplingParams
	if tempStr != "" {
		v, err := strconv.ParseFloat(tempStr, 64)
		if err != nil {
			return fmt.Errorf("temperature 必须是数字：%w", err)
		}
		sp.Temperature = &v
	}
	if topPStr != "" {
		v, err := strconv.ParseFloat(topPStr, 64)
		if err != nil {
			return fmt.Errorf("top_p 必须是数字：%w", err)
		}
		sp.TopP = &v
	}
	next[level] = sp
	d.SamplingMap.Set(next)
	d.ErrorMsg.Set("")
	return nil
}

// LoadSamplingLevelDraft fills SamplingTemp/SamplingTopP from SamplingMap for level.
func (d *ModelDraft) LoadSamplingLevelDraft(level string) {
	sp := d.SamplingMap.Peek()[strings.TrimSpace(level)]
	if sp.Temperature != nil {
		d.SamplingTemp.Set(strconv.FormatFloat(*sp.Temperature, 'f', -1, 64))
	} else {
		d.SamplingTemp.Set("")
	}
	if sp.TopP != nil {
		d.SamplingTopP.Set(strconv.FormatFloat(*sp.TopP, 'f', -1, 64))
	} else {
		d.SamplingTopP.Set("")
	}
}

// ToModelEntry validates and converts the draft signals into a config.ModelEntry.
func (d *ModelDraft) ToModelEntry() (config.ModelEntry, error) {
	id := strings.TrimSpace(d.ID.Peek())
	if id == "" {
		return config.ModelEntry{}, fmt.Errorf("模型 ID 不能为空")
	}
	entry := cloneDraftModelEntry(d.baseEntry)
	entry.ID = id
	entry.Label = strings.TrimSpace(d.Label.Peek())
	entry.Provider = strings.TrimSpace(d.Provider.Peek())
	entry.Protocol = strings.TrimSpace(d.Protocol.Peek())
	entry.BaseURL = strings.TrimSpace(d.BaseURL.Peek())
	entry.Credential = strings.TrimSpace(d.Credential.Peek())
	entry.ThinkingLevel = strings.TrimSpace(d.ThinkingLevel.Peek())
	entry.Badge = strings.TrimSpace(d.Badge.Peek())
	entry.Tags = parseTagsInput(d.Tags.Peek())
	entry.Rank = 0
	if rankStr := strings.TrimSpace(d.Rank.Peek()); rankStr != "" {
		r, err := strconv.Atoi(rankStr)
		if err != nil {
			return config.ModelEntry{}, fmt.Errorf("Rank 必须是整数：%w", err)
		}
		entry.Rank = r
	}
	entry.ContextWindow = config.IntOrString{}
	if cwStr := strings.TrimSpace(d.ContextWindow.Peek()); cwStr != "" {
		cw, err := parseIntOrString(cwStr)
		if err != nil {
			return config.ModelEntry{}, fmt.Errorf("上下文窗口格式无效：%w", err)
		}
		entry.ContextWindow = cw
	}
	entry.SamplingParamsByThinkingLevel = nil
	if sm := d.SamplingMap.Peek(); len(sm) > 0 {
		entry.SamplingParamsByThinkingLevel = maps.Clone(sm)
	}
	entry.Compaction = nil
	compMax := strings.TrimSpace(d.CompactionMaxContext.Peek())
	compRes := strings.TrimSpace(d.CompactionReserved.Peek())
	if compMax != "" || compRes != "" {
		cb := &config.CompactionBudget{}
		if compMax != "" {
			v, err := parseIntOrString(compMax)
			if err != nil {
				return config.ModelEntry{}, fmt.Errorf("Compaction max_context 格式无效：%w", err)
			}
			cb.MaxContext = v
		}
		if compRes != "" {
			v, err := parseIntOrString(compRes)
			if err != nil {
				return config.ModelEntry{}, fmt.Errorf("Compaction reserved 格式无效：%w", err)
			}
			cb.Reserved = v
		}
		entry.Compaction = cb
	}
	entry.ImageLimits = nil
	imgW := strings.TrimSpace(d.ImageMaxWidth.Peek())
	imgH := strings.TrimSpace(d.ImageMaxHeight.Peek())
	imgB := strings.TrimSpace(d.ImageMaxBytes.Peek())
	if imgW != "" || imgH != "" || imgB != "" {
		il := &config.ImageInputLimits{}
		if imgW != "" {
			v, err := strconv.Atoi(imgW)
			if err != nil || v < 0 {
				return config.ModelEntry{}, fmt.Errorf("Image max_width_px 必须是非负整数")
			}
			il.MaxWidthPx = v
		}
		if imgH != "" {
			v, err := strconv.Atoi(imgH)
			if err != nil || v < 0 {
				return config.ModelEntry{}, fmt.Errorf("Image max_height_px 必须是非负整数")
			}
			il.MaxHeightPx = v
		}
		if imgB != "" {
			v, err := strconv.Atoi(imgB)
			if err != nil || v < 0 {
				return config.ModelEntry{}, fmt.Errorf("Image max_bytes 必须是非负整数")
			}
			il.MaxBytes = v
		}
		entry.ImageLimits = il
	}
	return entry, nil
}

func cloneDraftModelEntry(m config.ModelEntry) config.ModelEntry {
	cp := m
	cp.Tags = slices.Clone(m.Tags)
	if m.SamplingParamsByThinkingLevel != nil {
		cp.SamplingParamsByThinkingLevel = make(map[string]config.SamplingParams, len(m.SamplingParamsByThinkingLevel))
		for k, v := range m.SamplingParamsByThinkingLevel {
			var sp config.SamplingParams
			if v.Temperature != nil {
				t := *v.Temperature
				sp.Temperature = &t
			}
			if v.TopP != nil {
				tp := *v.TopP
				sp.TopP = &tp
			}
			cp.SamplingParamsByThinkingLevel[k] = sp
		}
	}
	if m.Compaction != nil {
		c := *m.Compaction
		cp.Compaction = &c
	}
	if m.ImageLimits != nil {
		il := *m.ImageLimits
		cp.ImageLimits = &il
	}
	return cp
}

func parseTagsInput(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseIntOrString(raw string) (config.IntOrString, error) {
	if n, err := strconv.Atoi(raw); err == nil {
		return config.IntVal(n), nil
	}
	return config.StringVal(raw), nil
}
