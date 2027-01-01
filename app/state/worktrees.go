package state

import (
	"context"
	"errors"
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type TreeTarget = gitx.TreeTarget

type WorktreeDialog struct {
	Removal              *ui.Signal[*gitx.Removal]
	Repair               *ui.Signal[*gitx.Origin]
	Managed              map[string]gitx.Origin
	Creating             *ui.Signal[bool]
	Plan                 *ui.Signal[*gitx.Creation]
	Parent, Name, Branch *ui.Signal[string]
	Source               string
	List                 *ui.Signal[*gitx.WorktreeList]
	Busy                 *ui.Signal[bool]
	Error                *ui.Signal[string]
}

func (s *SidebarState) ShowWorktrees(cwd string) {
	d := &WorktreeDialog{Removal: ui.NewSignal[*gitx.Removal](nil), Repair: ui.NewSignal[*gitx.Origin](nil), Source: cwd, List: ui.NewSignal[*gitx.WorktreeList](nil), Busy: ui.NewSignal(true), Error: ui.NewSignal(""), Creating: ui.NewSignal(false), Plan: ui.NewSignal[*gitx.Creation](nil), Parent: ui.NewSignal(""), Name: ui.NewSignal(""), Branch: ui.NewSignal("")}
	s.Trees.Set(d)
	go func() {
		list, err := loadTrees(s.baseCtx, cwd)
		managed := map[string]gitx.Origin{}
		if p, ok := s.projects.(treeRegistry); ok && err == nil {
			for _, t := range list.Trees {
				if t.Main || t.Path == list.Root || t.Locked || t.Detached || t.Unavailable != "" {
					continue
				}
				if origin, ok := p.ManagedOrigin(s.baseCtx, t.Path); ok && origin.Removable() {
					managed[t.Path] = origin
				}
			}
		}
		s.postUI(func() {
			if s.Trees.Peek() != d {
				return
			}
			d.Busy.Set(false)
			if err != nil {
				d.Error.Set(err.Error())
				return
			}
			d.Managed = managed
			d.List.Set(&list)
		})
	}()
}

func loadTrees(ctx context.Context, cwd string) (gitx.WorktreeList, error) {
	r, e := workspace.Open(cwd)
	if e != nil {
		return gitx.WorktreeList{}, e
	}
	defer r.Close()
	if r.Identity().Path != cwd {
		return gitx.WorktreeList{}, errors.New("项目路径含别名，请从真实目录打开")
	}
	return gitx.Worktrees(ctx, r)
}

func (s *SidebarState) OpenWorktree(d *WorktreeDialog, t gitx.Worktree, id string, after func()) {
	if s.Trees.Peek() != d || d.Busy.Peek() || d.List.Peek() == nil || s.disposed.Load() {
		return
	}
	list := d.List.Peek()
	d.Busy.Set(true)
	d.Error.Set("")
	s.mu.Lock()
	nav := s.navGen
	s.mu.Unlock()
	go func() {
		target := &TreeTarget{List: *list, Tree: t}
		if p, ok := s.projects.(interface {
			ManagedOrigin(context.Context, string) (gitx.Origin, bool)
		}); ok {
			if origin, verified := p.ManagedOrigin(s.baseCtx, t.Path); verified {
				target.Origin = &origin
			}
		}
		check := func() error { return target.Check(s.baseCtx, t.Path) }
		var consume func() bool
		err := check()
		if err == nil && id != "" {
			err = s.checkTreeSession(id, t.Path)
			if err == nil && s.opts.SnapshotSession != nil {
				snap, e := s.opts.SnapshotSession(id)
				if e == nil && snap != nil {
					err = target.Check(s.baseCtx, snap.Cwd)
				} else if !errors.Is(e, runner.ErrSessionNotOpen) {
					err = gitx.ErrStale
				}
			}
		}
		if err == nil && s.baseCtx.Err() == nil {
			if p, ok := s.projects.(interface {
				RegisterChecked(string, func() error) error
			}); ok {
				err = p.RegisterChecked(t.Path, check)
			} else {
				err = s.projects.RegisterProject(t.Path)
			}
			if err == nil {
				consume, err = target.Handoff(s.baseCtx, t.Path)
			}
		}
		s.postUI(func() {
			if s.Trees.Peek() != d {
				return
			}
			d.Busy.Set(false)
			if err == nil && (consume == nil || !consume()) {
				err = gitx.ErrStale
			}
			if err != nil {
				d.Error.Set(err.Error())
				return
			}
			s.Trees.Set(nil)
			if !s.IsLatestNavigation(nav) {
				return
			}
			if id == "" {
				if s.OpenTreeWindow != nil {
					s.OpenTreeWindow(target)
				} else {
					s.OpenWindow(t.Path)
				}
				return
			}
			s.nextNavGen()
			if s.opts.OnOpenSession != nil {
				s.opts.OnOpenSession(id, runner.OpenOptions{Expected: target})
			}
			if after != nil {
				after()
			}
		})
	}()
}

func (s *SidebarState) checkTreeSession(id, path string) error {
	groups, err := s.projects.List(s.baseCtx)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if g.Cwd != path {
			continue
		}
		for _, sess := range g.Sessions {
			if sess.ID == id && sess.Cwd == path {
				return nil
			}
		}
	}
	return gitx.ErrStale
}

func (s *SidebarState) PlanTree(d *WorktreeDialog) {
	if s.Trees.Peek() != d || d.Busy.Peek() || d.List.Peek() == nil {
		return
	}
	list, parent, name, branch := d.List.Peek(), d.Parent.Peek(), d.Name.Peek(), d.Branch.Peek()
	d.Busy.Set(true)
	d.Error.Set("")
	go func() {
		plan, e := list.Plan(s.baseCtx, parent, name, branch)
		s.postUI(func() {
			if s.Trees.Peek() != d {
				return
			}
			d.Busy.Set(false)
			if e != nil {
				d.Error.Set(e.Error())
				return
			}
			if parent != d.Parent.Peek() || name != d.Name.Peek() || branch != d.Branch.Peek() {
				d.Error.Set("输入已变化，请重新核对")
				return
			}
			d.Plan.Set(&plan)
		})
	}()
}

func (s *SidebarState) CreateTree(d *WorktreeDialog) {
	if s.Trees.Peek() != d || d.Busy.Peek() || d.Plan.Peek() == nil {
		return
	}
	// Keep removal excluded across both Git creation and registry persistence.
	leave, err := workspace.Admit()
	if err != nil {
		d.Error.Set(err.Error())
		return
	}
	plan := d.Plan.Peek()
	d.Busy.Set(true)
	d.Error.Set("")
	go func() {
		defer leave()
		target, origin, e := plan.Create(s.baseCtx)
		created := e == nil
		var consume func() bool
		if created {
			if p, ok := s.projects.(interface {
				RegisterCreated(gitx.Origin, func() error) error
			}); ok {
				e = p.RegisterCreated(origin, func() error { return target.Check(s.baseCtx, origin.Path) })
			} else {
				e = errors.New("无法记录创建来源")
			}
			if e == nil {
				consume, e = target.Handoff(s.baseCtx, origin.Path)
			}
		}
		s.postUI(func() {
			if created && (e != nil || !consume() || s.OpenTreeWindow == nil) {
				if e == nil {
					e = gitx.ErrStale
				}
				e = fmt.Errorf("工作树已创建于 %s。请刷新列表，打开已有工作树。%w", plan.Path(), e)
			}
			if s.Trees.Peek() != d {
				msg := "工作树已创建，请从项目菜单打开 " + plan.Path()
				if e != nil {
					msg = e.Error()
				}
				s.ErrorMsg.Set(msg)
				return
			}
			d.Busy.Set(false)
			d.Plan.Set(nil)
			d.Creating.Set(false)
			if e != nil {
				d.Error.Set(e.Error())
				if created {
					d.List.Set(&target.List)
				}
				return
			}
			s.Trees.Set(nil)
			s.OpenTreeWindow(&target)
		})
	}()
}
