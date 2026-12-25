package state

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sparrow-agent/sparrow/core/runner"
)

const (
	// MaxImageAttachments caps the number of pending image attachments per draft.
	MaxImageAttachments = 8
	// MaxImageBytes caps each image attachment size at 20 MiB.
	MaxImageBytes = 20 << 20
)

// ThinkingLevels lists the supported reasoning effort levels in selector order.
var ThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

var supportedImageExts = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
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

// ImageAttachment holds raw bytes and decoded preview metadata for a draft attachment.
type ImageAttachment struct {
	ID        string
	Name      string
	MIMEType  string
	Bytes     []byte
	SizeBytes int
	Preview   ui.ImageSource
}

// ComposerState manages draft text, image attachments, per-session draft
// persistence, model/thinking hot-switching, compact, abort, and send actions.
type ComposerState struct {
	Draft             *ui.Signal[string]
	Attachments       *ui.Signal[[]*ImageAttachment]
	AvailableModels   *ui.Signal[[]config.ModelEntry]
	ModelOptionLabels ui.Reader[[]string]
	SelectedModel     *ui.Signal[string]
	SelectedThinking  *ui.Signal[string]
	Submitting        *ui.Signal[bool]
	ErrorMsg          *ui.Signal[string]

	runner  ComposerRunner
	chat    *ChatState
	catalog *config.Catalog

	baseCtx    context.Context
	baseCancel context.CancelFunc
	disposed   atomic.Bool
	nextAttID  atomic.Uint64

	mu       sync.Mutex
	ctx      *ui.Context
	focusFn  func()
	labelMap map[string]config.ModelEntry

	// UI-thread only state.
	currentSessionID     string
	draftsBySession      map[string]string
	attachmentsBySession map[string][]*ImageAttachment
	submittingBySession  map[string]bool
	deletedSessions      map[string]bool
}

// NewComposerState creates a ComposerState bound to r, chat, and catalog.
func NewComposerState(r ComposerRunner, chat *ChatState, catalog *config.Catalog) *ComposerState {
	var entries []config.ModelEntry
	if catalog != nil {
		entries = catalog.List(config.ModelFilter{})
	}
	labelMap, labels := buildModelLabelIndex(entries)

	avail := ui.NewSignalFunc(entries, nil)
	initialModel := ""
	if catalog != nil {
		if def, ok := catalog.Default(); ok {
			initialModel = findLabelForEntry(entries, labels, def.Provider, def.ID)
		}
	} else if len(labels) > 0 {
		initialModel = labels[0]
	}
	selectedModel := ui.NewSignal(initialModel)

	selectedThinking := ui.NewSignal("off")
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
		Draft:                ui.NewSignal(""),
		Attachments:          ui.NewSignalFunc([]*ImageAttachment(nil), nil),
		AvailableModels:      avail,
		ModelOptionLabels:    modelOptionLabels,
		SelectedModel:        selectedModel,
		SelectedThinking:     selectedThinking,
		Submitting:           ui.NewSignal(false),
		ErrorMsg:             ui.NewSignal(""),
		runner:               r,
		chat:                 chat,
		catalog:              catalog,
		baseCtx:              baseCtx,
		baseCancel:           baseCancel,
		labelMap:             labelMap,
		draftsBySession:      make(map[string]string),
		attachmentsBySession: make(map[string][]*ImageAttachment),
		submittingBySession:  make(map[string]bool),
		deletedSessions:      make(map[string]bool),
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
	s.ctx = c
	s.mu.Unlock()
}

// Dispose cancels pending operations and clears focus callbacks. Idempotent.
func (s *ComposerState) Dispose() {
	if !s.disposed.CompareAndSwap(false, true) {
		return
	}
	s.baseCancel()
	s.mu.Lock()
	s.ctx = nil
	s.focusFn = nil
	s.mu.Unlock()
}

// RegisterFocus installs the callback used to focus the composer TextArea.
func (s *ComposerState) RegisterFocus(fn func()) {
	s.mu.Lock()
	s.focusFn = fn
	s.mu.Unlock()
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

// DefaultNewSessionSelection returns the preferred model ID and thinking level
// for newly created sessions.
func (s *ComposerState) DefaultNewSessionSelection() (modelID, thinking string, ok bool) {
	sel := strings.TrimSpace(s.SelectedModel.Peek())
	var entry config.ModelEntry
	found := false
	if sel != "" {
		s.mu.Lock()
		entry, found = s.labelMap[sel]
		s.mu.Unlock()
	}
	if !found && s.catalog != nil {
		entry, found = s.catalog.Default()
	}
	if !found || strings.TrimSpace(entry.ID) == "" {
		return "", "", false
	}
	thinking = strings.TrimSpace(s.SelectedThinking.Peek())
	if thinking == "" || thinking == "off" {
		if entry.ThinkingLevel != "" {
			thinking = entry.ThinkingLevel
		}
	}
	return entry.ID, thinking, true
}

// OnSessionSwitching preserves prevID's draft and attachments and restores
// nextID's saved draft and attachments. Same-ID reloads are no-ops.
func (s *ComposerState) OnSessionSwitching(prevID, nextID string) {
	if prevID == nextID {
		return
	}
	if prevID != "" {
		s.draftsBySession[prevID] = s.Draft.Peek()
		s.attachmentsBySession[prevID] = slices.Clone(s.Attachments.Peek())
	}
	s.currentSessionID = nextID
	s.Draft.Set(s.draftsBySession[nextID])
	s.Attachments.Set(slices.Clone(s.attachmentsBySession[nextID]))
	s.Submitting.Set(s.submittingBySession[nextID])
	s.ErrorMsg.Set("")
}

// OnSessionDeleted clears persisted draft/attachment state for sessionID.
func (s *ComposerState) OnSessionDeleted(sessionID string) {
	delete(s.draftsBySession, sessionID)
	delete(s.attachmentsBySession, sessionID)
	delete(s.submittingBySession, sessionID)
	if sessionID != "" {
		s.deletedSessions[sessionID] = true
	}
	if s.currentSessionID == sessionID {
		s.currentSessionID = ""
		s.Draft.Set("")
		s.Attachments.Set(nil)
		s.Submitting.Set(false)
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
	sid, ok := s.chat.DisplayedSessionID()
	if !ok {
		return
	}
	if s.submittingBySession[sid] || s.Submitting.Peek() {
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
	if strings.TrimSpace(text) == "" && len(atts) == 0 {
		return
	}

	imgs := make([]runner.ImageInput, len(atts))
	for i, a := range atts {
		imgs[i] = runner.ImageInput{
			Data:     slices.Clone(a.Bytes),
			MIMEType: a.MIMEType,
		}
	}
	req := runner.SendRequest{Text: text, Images: imgs}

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
			// Clear only the originating session's draft and attachments.
			if s.currentSessionID == sid {
				s.Draft.Set("")
				s.Attachments.Set(nil)
				s.ErrorMsg.Set("")
			}
			delete(s.draftsBySession, sid)
			delete(s.attachmentsBySession, sid)
		})
	}()
}

// AddImageBytes validates, decodes, and appends raw image bytes to the draft.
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
	targetSID := s.currentSessionID
	if len(s.Attachments.Peek()) >= MaxImageAttachments {
		s.ErrorMsg.Set(fmt.Sprintf("最多支持 %d 张图片附件", MaxImageAttachments))
		return
	}
	data := slices.Clone(raw)
	go s.decodeAndAppend(targetSID, name, mimeType, data)
}

// AddFiles validates dropped file paths, reads image bytes off the UI thread,
// decodes thumbnails, and appends valid attachments.
func (s *ComposerState) AddFiles(paths []string) {
	if s.disposed.Load() || len(paths) == 0 {
		return
	}
	targetSID := s.currentSessionID
	existingCount := len(s.Attachments.Peek())
	remaining := MaxImageAttachments - existingCount
	if remaining <= 0 {
		s.ErrorMsg.Set(fmt.Sprintf("最多支持 %d 张图片附件", MaxImageAttachments))
		return
	}

	var validPaths []struct {
		path string
		mime string
		name string
	}
	var rejected []string
	for _, p := range paths {
		ext := strings.ToLower(filepath.Ext(p))
		mime, ok := supportedImageExts[ext]
		if !ok {
			rejected = append(rejected, filepath.Base(p))
			continue
		}
		if len(validPaths) >= remaining {
			s.ErrorMsg.Set(fmt.Sprintf("最多支持 %d 张图片附件，多余文件已忽略", MaxImageAttachments))
			break
		}
		validPaths = append(validPaths, struct {
			path string
			mime string
			name string
		}{path: p, mime: mime, name: filepath.Base(p)})
	}

	if len(rejected) > 0 {
		s.ErrorMsg.Set("不支持的文件格式：" + strings.Join(rejected, ", ") + "（仅支持 PNG/JPG/WebP/GIF）")
	}
	if len(validPaths) == 0 {
		return
	}

	go func() {
		for _, item := range validPaths {
			if s.disposed.Load() {
				return
			}
			info, err := os.Stat(item.path)
			if err != nil {
				msg := fmt.Sprintf("读取图片 %s 失败：%v", item.name, err)
				s.postUI(func() {
					if s.currentSessionID == targetSID {
						s.ErrorMsg.Set(msg)
					}
				})
				continue
			}
			if info.Size() > MaxImageBytes {
				msg := fmt.Sprintf("图片 %s 超过大小上限（20 MB）", item.name)
				s.postUI(func() {
					if s.currentSessionID == targetSID {
						s.ErrorMsg.Set(msg)
					}
				})
				continue
			}
			f, err := os.Open(item.path)
			if err != nil {
				msg := fmt.Sprintf("打开图片 %s 失败：%v", item.name, err)
				s.postUI(func() {
					if s.currentSessionID == targetSID {
						s.ErrorMsg.Set(msg)
					}
				})
				continue
			}
			raw, readErr := io.ReadAll(io.LimitReader(f, MaxImageBytes+1))
			_ = f.Close()
			if readErr != nil {
				msg := fmt.Sprintf("读取图片 %s 失败：%v", item.name, readErr)
				s.postUI(func() {
					if s.currentSessionID == targetSID {
						s.ErrorMsg.Set(msg)
					}
				})
				continue
			}
			if len(raw) > MaxImageBytes {
				msg := fmt.Sprintf("图片 %s 超过大小上限（20 MB）", item.name)
				s.postUI(func() {
					if s.currentSessionID == targetSID {
						s.ErrorMsg.Set(msg)
					}
				})
				continue
			}
			s.decodeAndAppend(targetSID, item.name, item.mime, raw)
		}
	}()
}

func (s *ComposerState) decodeAndAppend(targetSID, name, mimeType string, raw []byte) {
	if s.disposed.Load() {
		return
	}
	preview, err := ui.DecodeImage(raw)
	if err != nil || preview == nil {
		msg := fmt.Sprintf("图片 %s 解码失败", name)
		s.postUI(func() {
			if s.currentSessionID == targetSID {
				s.ErrorMsg.Set(msg)
			}
		})
		return
	}
	att := &ImageAttachment{
		ID:        fmt.Sprintf("att-%d", s.nextAttID.Add(1)),
		Name:      name,
		MIMEType:  mimeType,
		Bytes:     raw,
		SizeBytes: len(raw),
		Preview:   preview,
	}
	s.postUI(func() {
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
		if targetSID != "" && s.deletedSessions[targetSID] {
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

// ApplySelectedModel sends SetModel for the user's selected catalog entry.
func (s *ComposerState) ApplySelectedModel() {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok {
		return
	}
	if s.chat.Status.Peek().State != runner.StateIdle {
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

	go func() {
		err := s.runner.SetModel(s.baseCtx, sid, modelID, opts...)
		s.postUI(func() {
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
				s.ErrorMsg.Set("")
			}
		})
	}()
}

// ApplySelectedThinking sends SetThinkingLevel for the user's selection.
func (s *ComposerState) ApplySelectedThinking() {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok {
		return
	}
	if s.chat.Status.Peek().State != runner.StateIdle {
		s.revertThinkingIfDisplayed(sid)
		return
	}
	level := strings.TrimSpace(s.SelectedThinking.Peek())
	if level == "" {
		return
	}

	go func() {
		err := s.runner.SetThinkingLevel(s.baseCtx, sid, level)
		s.postUI(func() {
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
				s.ErrorMsg.Set("")
			}
		})
	}()
}

// TriggerCompact manually compacts context for the active idle session.
func (s *ComposerState) TriggerCompact() {
	if s.disposed.Load() || s.runner == nil || s.chat == nil {
		return
	}
	sid, ok := s.chat.DisplayedSessionID()
	if !ok || s.chat.Status.Peek().State != runner.StateIdle {
		return
	}

	go func() {
		res, err := s.runner.Compact(s.baseCtx, sid, "")
		s.postUI(func() {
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
