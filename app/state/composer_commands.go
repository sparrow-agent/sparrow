package state

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sparrow-agent/sparrow/core/compose"
	"github.com/sparrow-agent/sparrow/core/runner"
)

type CommandDialog struct{ Name string }

// CompletionDir is read on the UI thread. Never index an implicit fallback.
func (s *ComposerState) CompletionDir() string {
	sid, cwd := s.chat.SessionID.Peek(), s.chat.Cwd.Peek()
	if sid != "" {
		return cwd
	}
	draft, fallback := s.DraftCwd.Peek(), s.DraftCwdIsFallback.Peek()
	if fallback || s.confirmProject {
		return ""
	}
	return draft
}

// Candidates runs on a worker and only touches the thread-safe index and service.
func (s *ComposerState) Candidates(ctx context.Context, cwd string, t compose.Token) ([]compose.Candidate, error) {
	return s.index.Candidates(ctx, s.extensions, cwd, t)
}

func (s *ComposerState) PinCommand(c compose.Candidate) {
	if c.CommandPath == "" {
		delete(s.draftCommands, s.currentSessionID)
		return
	}
	s.draftCommands[s.currentSessionID] = c
}

func (s *ComposerState) request(text string, atts []*ImageAttachment) (runner.SendRequest, map[string]bool) {
	ids := make(map[string]bool, len(atts))
	req := runner.SendRequest{Text: text}
	for _, b := range s.TerminalBlocks.Peek() {
		req.Terminal = append(req.Terminal, *b)
	}
	name, _ := compose.Slash(text, "")
	if c := s.draftCommands[s.currentSessionID]; name == c.Value {
		req.CommandPath = c.CommandPath
	}
	for _, a := range atts {
		ids[a.ID] = true
		req.Images = append(req.Images, runner.ImageInput{Data: slices.Clone(a.Bytes), MIMEType: a.MIMEType})
	}
	return req, ids
}

// handleLocal runs before send/queue/edit routing, including on a cold draft.
func (s *ComposerState) handleLocal() bool {
	text := s.Draft.Peek()
	var previous string
	edit := s.chat.EditingBranch.Peek()
	if edit != nil {
		previous = edit.OriginalText
	}
	name, args := compose.Slash(text, previous)
	if !compose.IsLocal(name) {
		return false
	}
	sid, active := s.chat.DisplayedSessionID()
	if s.Submitting.Peek() || s.ConfigPending.Peek() || s.chat.BranchSwitching.Peek() || edit != nil ||
		(s.chat.SessionID.Peek() != "" && (!active || s.chat.Status.Peek().State != runner.StateIdle)) {
		s.ErrorMsg.Set("请在会话空闲且未编辑分支时使用本地命令")
		return true
	}
	if len(s.TerminalBlocks.Peek()) > 0 {
		s.ErrorMsg.Set("本地命令不能携带终端输出，请先移除引用")
		return true
	}
	if len(s.Attachments.Peek()) > 0 || s.reservedSlotsBySession[sid] > 0 {
		s.ErrorMsg.Set("本地命令不能携带图片，请先移除附件")
		return true
	}
	s.ErrorMsg.Set("")
	if args != "" && name != "model" && name != "think" {
		s.ErrorMsg.Set(fmt.Sprintf("/%s 不需要参数", name))
		return true
	}
	done := func() {
		if s.currentSessionID == sid && s.Draft.Peek() == text {
			s.Draft.Set("")
		}
	}
	switch name {
	case "new":
		if s.newDraft == nil {
			s.ErrorMsg.Set("当前窗口无法新建会话")
			return true
		}
		done()
		s.newDraft()
	case "compact":
		if !active {
			s.ErrorMsg.Set("请先打开要压缩的会话")
			return true
		}
		s.triggerCompact(done)
	case "help":
		done()
		s.CommandDialog.Set(&CommandDialog{Name: name})
	case "model", "think":
		if args == "" {
			s.CommandDialog.Set(&CommandDialog{Name: name})
			return true
		}
		if name == "think" {
			if !slices.Contains(ThinkingLevels, args) {
				s.ErrorMsg.Set("未知思考等级，请使用 /think 选择")
				return true
			}
			s.SelectedThinking.Set(args)
			if active {
				s.applySelectedThinking(done)
			} else {
				done()
			}
			return true
		}
		entries := s.AvailableModels.Peek()
		_, labels := buildModelLabelIndex(entries)
		var hits []string
		for i, e := range entries {
			if labels[i] == args || e.ID == args || e.Provider+"/"+e.ID == args {
				hits = append(hits, labels[i])
			}
		}
		if len(hits) != 1 {
			s.ErrorMsg.Set("找不到唯一模型，请使用 /model 选择")
			return true
		}
		s.SelectedModel.Set(hits[0])
		if active {
			s.applySelectedModel(done)
		} else {
			done()
		}
	}
	return true
}

// ChooseCommandOption only applies the picker to the draft that opened it.
func (s *ComposerState) ChooseCommandOption(value string) {
	d := s.CommandDialog.Peek()
	s.CommandDialog.Set(nil)
	if d == nil || value == "" || (d.Name != "model" && d.Name != "think") || strings.TrimSpace(s.Draft.Peek()) != "/"+d.Name {
		return
	}
	s.Draft.Set("/" + d.Name + " " + value)
	s.handleLocal()
}

// AddTerminal preserves the editor, pinned command, attachments and edit target.
func (s *ComposerState) AddTerminal(id, source, text string) bool {
	current, ok := s.chat.DisplayedSessionID()
	if !ok || current != id || s.currentSessionID != id || s.chat.SessionID.Peek() != id || s.disposed.Load() || s.Submitting.Peek() || s.chat.BranchSwitching.Peek() || text == "" {
		return false
	}
	s.TerminalBlocks.Set(append(slices.Clone(s.TerminalBlocks.Peek()), &compose.TerminalBlock{Source: source, Text: text}))
	return true
}

func (s *ComposerState) RemoveTerminal(block *compose.TerminalBlock) {
	blocks := s.TerminalBlocks.Peek()
	if i := slices.Index(blocks, block); i >= 0 {
		s.TerminalBlocks.Set(slices.Delete(slices.Clone(blocks), i, i+1))
		s.FocusInput()
	}
}
