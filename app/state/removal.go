package state

import (
	"context"
	"errors"
	"fmt"

	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type DirectoryUse = workspace.Use
type treeRegistry interface {
	ManagedOrigin(context.Context, string) (gitx.Origin, bool)
	ForgetRemoved(gitx.Origin) error
}

// DirectoryUses is called on the UI thread, including for hidden windows.
// Copy strings only. Resolve aliases and check ancestry on the worker.
func (a *AppStore) DirectoryUses(window int) ([]DirectoryUse, error) {
	// A shell can cd outside its launch directory at any time.
	if workspace.HasActiveTerminals() {
		return nil, workspace.ErrActiveTerminal
	}
	c := a.Composer
	a.Chat.bufMu.Lock()
	opening := a.Chat.opening
	a.Chat.bufMu.Unlock()
	if opening != "" || c.TreePending {
		return nil, fmt.Errorf("窗口 %d 正在打开会话或核对工作树", window)
	}
	var out []DirectoryUse
	add := func(path, kind string) {
		out = append(out, DirectoryUse{Path: path, Reason: fmt.Sprintf("窗口 %d 的%s", window, kind)})
	}
	if path := a.Chat.Cwd.Peek(); path != "" {
		add(path, "当前会话")
	}
	if path := c.DraftCwd.Peek(); path != "" {
		add(path, "草稿目录")
	}
	pending := map[string]bool{}
	for id, v := range c.draftsBySession {
		if v != "" {
			pending[id] = true
		}
	}
	for id, blocks := range c.terminalBySession {
		if len(blocks) > 0 {
			pending[id] = true
		}
	}
	for id, v := range c.attachmentsBySession {
		if len(v) > 0 {
			pending[id] = true
		}
	}
	for id, n := range c.reservedSlotsBySession {
		if n > 0 {
			pending[id] = true
		}
	}
	for id, v := range c.submittingBySession {
		if v {
			pending[id] = true
		}
	}
	for id, v := range c.configPendingBySession {
		if v {
			pending[id] = true
		}
	}
	for id := range pending {
		if id != "" && id != c.currentSessionID {
			add(c.sessionDirs[id], "缓存草稿或未完成操作 "+id)
		}
	}
	return out, nil
}

func (s *SidebarState) removalCheck(d *WorktreeDialog, t gitx.Worktree, commit bool) {
	if s.Trees.Peek() != d || d.Busy.Peek() || s.WindowUses == nil || d.List.Peek() == nil {
		return
	}
	list, plan := d.List.Peek(), d.Removal.Peek()
	p, ok := s.projects.(treeRegistry)
	runner, has := s.runner.(interface {
		DirectoryUses() ([]DirectoryUse, error)
	})
	if !ok || !has || commit && (plan == nil || plan.Tree() != t) {
		d.Error.Set("无法核实工作树占用")
		return
	}
	release := func() {}
	if commit {
		var e error
		release, e = workspace.ReserveRemoval()
		if e != nil {
			d.Removal.Set(nil)
			d.Error.Set(e.Error())
			return
		}
	}
	uses, e := s.WindowUses()
	if e != nil {
		release()
		d.Removal.Set(nil)
		d.Error.Set(e.Error())
		return
	}
	d.Error.Set("")
	d.Busy.Set(true)
	go func() {
		var origin gitx.Origin
		var inspected gitx.Removal
		var repair bool
		var err error
		func() {
			defer release()
			unused := func() error {
				live, err := runner.DirectoryUses()
				if err != nil {
					return err
				}
				if s.ScheduleUses != nil {
					tasks, err := s.ScheduleUses()
					if err != nil {
						return err
					}
					live = append(live, tasks...)
				}
				return workspace.CheckUses(t.Path, append(live, uses...))
			}
			var found bool
			origin, found = p.ManagedOrigin(s.baseCtx, t.Path)

			if !found || commit && origin != plan.Origin() {
				err = errors.New("无法核实创建来源，请刷新")
			} else if commit {
				err = plan.Remove(s.baseCtx, unused)
				if err == nil {
					if err = p.ForgetRemoved(origin); err != nil {
						repair = true
						err = fmt.Errorf("工作树已移除，本地登记清理失败。%w", err)
					}
				}
			} else if err = unused(); err == nil {
				inspected, err = list.InspectRemoval(s.baseCtx, t, origin)
			}
		}()

		s.postUI(func() {
			if s.Trees.Peek() != d {
				if err != nil {
					s.ErrorMsg.Set(err.Error())
				}
				return
			}
			d.Busy.Set(false)
			d.Removal.Set(nil)
			if err != nil {
				d.Error.Set(t.Path + " · " + err.Error())
				if repair {
					d.Repair.Set(&origin)
				}
				return
			}
			if commit {
				s.ShowWorktrees(d.Source)
				return
			}
			d.Removal.Set(&inspected)
		})
	}()
}
func (s *SidebarState) InspectTree(d *WorktreeDialog, t gitx.Worktree) { s.removalCheck(d, t, false) }
func (s *SidebarState) RemoveTree(d *WorktreeDialog) {
	if plan := d.Removal.Peek(); plan != nil {
		s.removalCheck(d, plan.Tree(), true)
	}
}
func (s *SidebarState) RepairTree(d *WorktreeDialog) {
	o := d.Repair.Peek()
	if o == nil || s.Trees.Peek() != d || d.Busy.Peek() {
		return
	}
	d.Busy.Set(true)
	go func() {
		e := s.projects.(treeRegistry).ForgetRemoved(*o)
		s.postUI(func() {
			if s.Trees.Peek() != d {
				return
			}
			d.Busy.Set(false)
			if e != nil {
				d.Error.Set(e.Error())
				return
			}
			s.ShowWorktrees(d.Source)
		})
	}()
}
