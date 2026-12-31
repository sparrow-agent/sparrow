package state

import (
	"context"
	"errors"
	"github.com/sparrow-agent/sparrow/core/runner"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type TreeTarget = gitx.TreeTarget

type WorktreeDialog struct {
	Source string
	List   *ui.Signal[*gitx.WorktreeList]
	Busy   *ui.Signal[bool]
	Error  *ui.Signal[string]
}

func (s *SidebarState) ShowWorktrees(cwd string) {
	d := &WorktreeDialog{cwd, ui.NewSignal[*gitx.WorktreeList](nil), ui.NewSignal(true), ui.NewSignal("")}
	s.Trees.Set(d)
	go func() {
		list, err := loadTrees(s.baseCtx, cwd)
		s.postUI(func() {
			if s.Trees.Peek() != d {
				return
			}
			d.Busy.Set(false)
			if err != nil {
				d.Error.Set(err.Error())
				return
			}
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
