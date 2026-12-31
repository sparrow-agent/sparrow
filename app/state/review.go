package state

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/core/gitx"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
)

// Review belongs to one window. Each status request owns its comparisons.
type Review struct {
	Visible, Unified         *ui.Signal[bool]
	Snapshot                 *ui.Signal[*gitx.Snapshot]
	Mode                     *ui.Signal[gitx.Mode]
	Path, Message            *ui.Signal[string]
	Diff                     *ui.Signal[*gitx.Comparison]
	files                    *Files
	cancel, stopDiff         context.CancelFunc
	ctx                      context.Context
	pending, loading, hidden bool
	jump                     string
	status                   func(context.Context, *ws.Root) (gitx.Snapshot, error)
	compare                  func(context.Context, *ws.Root, gitx.Snapshot, gitx.Mode, string) (gitx.Comparison, error)
}

func newReview(f *Files) *Review {
	return &Review{files: f, Visible: ui.NewSignal(false), Unified: ui.NewSignal(false),
		Snapshot: ui.NewSignal[*gitx.Snapshot](nil), Mode: ui.NewSignal(gitx.Net),
		Path: ui.NewSignal(""), Message: ui.NewSignal(""), Diff: ui.NewSignal[*gitx.Comparison](nil),
		status: gitx.Status, compare: gitx.Compare}
}
func group(s gitx.Snapshot, m gitx.Mode) []gitx.File {
	var rows []gitx.File
	for _, f := range s.Files {
		if m == gitx.Net && f.Net || m == gitx.Staged && f.Staged() || m == gitx.Unstaged && f.Unstaged() || m == gitx.NewFile && f.Untracked {
			rows = append(rows, f)
		}
	}
	return rows
}
func preferred(s gitx.Snapshot, p string) gitx.Mode {
	f, _ := s.Find(p)
	switch {
	case f.Untracked:
		return gitx.NewFile
	case s.Head != "":
		return gitx.Net
	case f.Unstaged():
		return gitx.Unstaged
	default:
		return gitx.Staged
	}
}
func (r *Review) reset() {
	if r.cancel != nil {
		r.cancel()
	}
	r.pending = false
	r.loading = false
	r.jump = ""
	r.Snapshot.Set(nil)
	r.Message.Set("")
	r.SelectGroup(gitx.Net)
}
func (r *Review) SelectGroup(m gitx.Mode) {
	if r.stopDiff != nil {
		r.stopDiff()
	}
	r.Mode.Set(m)
	r.Path.Set("")
	r.Diff.Set(nil)
}
func (r *Review) Open(path string) {
	r.reset()
	r.Visible.Set(true)
	r.jump = path
	r.Refresh()
}
func (r *Review) FilesTab() {
	r.reset()
	r.Visible.Set(false)
}
func (r *Review) Preview() {
	p := r.Path.Peek()
	r.FilesTab()
	if p != "" {
		r.files.Read(p, 0)
	}
}
func (r *Review) Hide(hidden bool) {
	r.hidden = hidden
	if !hidden && r.pending {
		r.Refresh()
	}
}
func (r *Review) Refresh() {
	if !r.Visible.Peek() {
		return
	}
	f := r.files
	root, ok := f.source.(*ws.Root)
	if r.hidden || r.loading || !ok {
		r.pending = true
		return
	}
	if r.cancel != nil {
		r.cancel()
	}
	r.ctx, r.cancel = context.WithCancel(f.ctx)
	ctx := r.ctx
	r.loading = true
	r.pending = false
	r.Snapshot.Set(nil)
	r.Diff.Set(nil)
	r.Message.Set("正在读取 Git 状态…")
	go func() {
		snap, e := r.status(ctx, root)
		f.post(func() {
			if ctx.Err() != nil {
				return
			}
			r.loading = false
			if r.pending {
				r.Refresh()
				return
			}
			if e != nil {
				if errors.Is(e, ws.ErrRootChanged) {
					r.invalidate()
					return
				}
				if errors.Is(e, gitx.ErrNoRepo) && r.jump != "" {
					r.Path.Set(r.jump)
					r.Preview()
					return
				}
				r.Message.Set(e.Error())
				return
			}
			r.Snapshot.Set(&snap)
			r.Message.Set("")
			p := r.Path.Peek()
			m := r.Mode.Peek()
			if r.jump != "" {
				p = r.jump
				r.jump = ""
				if _, found := snap.Find(p); !found {
					for _, it := range snap.Files {
						if it.Original == p {
							p = it.Path
							break
						}
					}
				}
				m = preferred(snap, p)
			} else if p == "" && snap.Head == "" && m == gitx.Net {
				m = gitx.Staged
			}
			r.SelectGroup(m)
			if p != "" {
				r.Choose(p)
			}
		})
	}()
}
func (r *Review) Choose(p string) {
	s := r.Snapshot.Peek()
	if s == nil || r.ctx.Err() != nil {
		return
	}
	if r.stopDiff != nil {
		r.stopDiff()
	}
	ctx, cancel := context.WithCancel(r.ctx)
	r.stopDiff = cancel
	m := r.Mode.Peek()
	r.Path.Set(p)
	r.Diff.Set(nil)
	if _, ok := s.Find(p); !ok {
		r.Diff.Set(&gitx.Comparison{Notice: "当前没有差异，文件可能已提交或还原"})
		return
	}
	if !available(*s, m, p) {
		r.Diff.Set(&gitx.Comparison{Notice: "此组已无该文件的变更，请切换比较基准"})
		return
	}
	root := r.files.source.(*ws.Root)
	go func() {
		v, e := r.compare(ctx, root, *s, m, p)
		if e != nil {
			v = gitx.Comparison{Notice: e.Error()}
		}
		if len(v.Old.Text)+len(v.New.Text) > 1<<20 || strings.Count(v.Old.Text, "\n")+strings.Count(v.New.Text, "\n") > 20000 {
			v = gitx.Comparison{Notice: "差异过大，仅展示状态"}
		}
		r.files.post(func() {
			if ctx.Err() == nil {
				if errors.Is(e, ws.ErrRootChanged) {
					r.invalidate()
					return
				}
				r.Diff.Set(&v)
			}
		})
	}()
}

func (r *Review) Rows(m gitx.Mode) []gitx.File {
	if s := r.Snapshot.Get(); s != nil {
		return group(*s, m)
	}
	return nil
}
func (r *Review) Switch(m gitx.Mode) {
	p := r.Path.Peek()
	r.SelectGroup(m)
	if p == "" {
		return
	}
	s := r.Snapshot.Peek()
	if s == nil {
		return
	}
	if available(*s, m, p) {
		r.Choose(p)
	}
}
func available(s gitx.Snapshot, m gitx.Mode, p string) bool {
	for _, it := range s.Files {
		if it.Path == p && (m == gitx.Net && !it.Untracked && s.Head != "" || m == gitx.Staged && it.Staged() || m == gitx.Unstaged && it.Unstaged() || m == gitx.NewFile && it.Untracked) {
			return true
		}
	}
	return false
}
func (r *Review) invalidate() {
	f := r.files
	f.Dispose()
	r.FilesTab()
	f.revoked = true
	f.cache = nil
	f.bump()
	f.Preview.Set(nil)
	f.Message.Set(ws.ErrRootChanged.Error())
}

// WatchActivation also retries failed status reads and queues a single
// follow-up when activation happens during an outstanding request.
func (r *Review) WatchActivation(c *ui.Context) {
	ui.Watch(c.WindowActive().Get, func(active, prev bool) {
		if active && !prev && r.Visible.Peek() {
			r.Refresh()
		}
	})
}
