package state

import (
	"context"
	"errors"
	"fmt"

	"github.com/egoist/mygo/ui"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
)

type draftTreeKey struct{}
type FileTarget struct {
	Tree         *TreeTarget
	Session, Dir string
	Draft        uint64
}
type fileSource interface {
	ReadDir(context.Context, string) (ws.Listing, error)
	ReadPreview(context.Context, string) (ws.Preview, error)
	Close() error
}
type folder struct {
	items   []ws.Entry
	message string
}
type fileMemory struct {
	identity  ws.Identity
	revoked   bool
	Last      string
	Positions map[string]float64
	Expanded  *ui.Set[string]
	Selected  *ui.Signal[string]
}
type Files struct {
	Review *Review
	*fileMemory
	Preview                *ui.Signal[*FilePreview]
	pending                fileSource
	Actual                 *ui.Signal[string]
	stopRead               context.CancelFunc
	listCtx                context.Context
	stopList               context.CancelFunc
	Active, Confirm, Local *ui.Signal[bool]
	Target                 FileTarget
	Message                *ui.Signal[string]
	revision               *ui.Signal[int]
	cache                  map[string]*folder
	history                map[FileTarget]*fileMemory
	open                   func(string) (fileSource, error)
	source                 fileSource
	post                   func(func())
	ctx                    context.Context
	cancel                 context.CancelFunc
}

func NewFiles() *Files {
	f := &Files{
		Actual: ui.NewSignal(""), Preview: ui.NewSignal[*FilePreview](nil),
		Active: ui.NewSignal(false), Confirm: ui.NewSignal(false), Local: ui.NewSignal(false),
		Message: ui.NewSignal(""), revision: ui.NewSignal(0),
		history: make(map[FileTarget]*fileMemory), post: ui.Current().Post,
		open: func(p string) (fileSource, error) { return ws.Open(p) },
	}
	f.Review = newReview(f)
	return f
}
func (f *Files) Dispose() {
	if f.cancel != nil {
		f.cancel()
	}
	f.source = nil
	f.pending = nil
}
func (f *Files) Exit() {
	f.Review.FilesTab()
	f.Dispose()
	f.Active.Set(false)
	f.Preview.Set(nil)
	f.cache = nil
}
func (f *Files) Start(t FileTarget, confirmed bool) {
	f.Dispose()
	f.ReturnToTree()
	f.Review.FilesTab()
	f.Target = t
	f.Actual.Set("")
	for k := range f.history {
		if k.Session == "" && t.Session == "" && k.Draft != t.Draft {
			delete(f.history, k)
		}
	}
	m := f.history[t]
	if m == nil {
		m = &fileMemory{Positions: map[string]float64{}, Expanded: ui.NewSet[string](), Selected: ui.NewSignal("")}
		f.history[t] = m
	}
	f.fileMemory = m
	f.Active.Set(true)
	f.Confirm.Set(!confirmed)
	f.Message.Set("")
	f.Local.Set(false)
	f.cache = make(map[string]*folder)
	f.bump()
	if !confirmed {
		return
	}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	ctx, open := f.ctx, f.open
	f.Message.Set("正在打开目录…")
	go func() {
		root, e := open(t.Dir)
		if e == nil && t.Tree != nil {
			if err := t.Tree.Check(ctx, t.Dir); err != nil {
				root.Close()
				e = err
			}
		}
		f.post(func() {
			if ctx.Err() != nil {
				return
			}
			if e != nil {
				f.Review.FilesTab()
				f.revoked = true
				f.Message.Set("目录不可用，请返回对话重新选择：" + e.Error())
				return
			}
			f.Message.Set("")
			if real, ok := root.(*ws.Root); ok {
				id := real.Identity()
				if f.revoked || f.identity.Path != "" && !f.identity.Same(id) {
					f.Review.FilesTab()
					f.revoked = true
					f.pending = root
					f.Actual.Set(id.Path)
					f.Confirm.Set(true)
					return
				}
				f.identity = id
			}
			f.attach(root)
		})
		if e == nil {
			<-ctx.Done()
			root.Close()
		}
	}()
}

// ConfirmRoot accepts only the exact pinned replacement shown to the user.
func (f *Files) ConfirmRoot() {
	if f.pending == nil {
		f.Start(f.Target, true)
		return
	}
	root := f.pending
	f.pending = nil
	m := &fileMemory{identity: root.(*ws.Root).Identity(), Positions: map[string]float64{}, Expanded: ui.NewSet[string](), Selected: ui.NewSignal("")}
	f.fileMemory = m
	f.history[f.Target] = m
	f.Confirm.Set(false)
	f.attach(root)
}
func (f *Files) attach(root fileSource) {
	f.source = root
	f.stopListing()
	if f.Review.Visible.Peek() {
		f.Review.Refresh()
	} else if f.Last != "" {
		f.Read(f.Last, 0)
	}
	f.Load(".")
}
func (f *Files) bump() { f.revision.Update(func(i int) int { return i + 1 }) }
func (f *Files) Children(p string) []ws.Entry {
	f.revision.Get()
	if v := f.cache[p]; v != nil && v.items != nil {
		return v.items
	}
	return []ws.Entry{}
}
func (f *Files) FolderStatus(p string) string {
	f.revision.Get()
	if v := f.cache[p]; v != nil {
		return v.message
	}
	return ""
}
func (f *Files) stopListing() {
	if f.stopList != nil {
		f.stopList()
	}
	f.listCtx, f.stopList = context.WithCancel(f.ctx)
}
func (f *Files) Refresh() {
	if f.source == nil {
		return
	}
	f.stopListing()
	f.cache = make(map[string]*folder)
	f.Local.Set(false)
	if v := f.Preview.Peek(); v != nil {
		f.Read(v.Path, 0)
	}
	f.Load(".")
}
func (f *Files) Load(p string) {
	ctx, root := f.listCtx, f.source
	if root == nil || ctx.Err() != nil || f.cache[p] != nil {
		return
	}
	v := &folder{message: "加载中…"}
	f.cache[p] = v
	f.bump()
	go func() {
		list, e := root.ReadDir(ctx, p)
		f.post(func() {
			if ctx.Err() != nil || f.cache[p] != v {
				return
			}
			defer f.bump()
			if e != nil {
				if errors.Is(e, ws.ErrRootChanged) {
					f.Review.FilesTab()
					f.revoked = true
					f.Dispose()
					f.cache = nil
					f.Preview.Set(nil)
					f.Message.Set(e.Error())
					return
				}
				v.message = "读取失败，请刷新：" + e.Error()
				return
			}
			v.items = list.Entries
			v.message = ""
			if len(v.items) == 0 {
				v.message = "空目录"
			}
			if list.LocalRulesOnly {
				f.Local.Set(true)
			}
			for _, it := range v.items {
				if it.Mode.IsDir() && f.Expanded.PeekHas(it.Path) {
					f.Load(it.Path)
				}
			}
		})
	}()
}

type FilePreview struct {
	Path, Notice string
	Line         int
	Data         *ws.Preview
}

func (f *Files) ReturnToTree() {
	if f.stopRead != nil {
		f.stopRead()
	}
	f.Preview.Set(nil)
}
func (f *Files) Read(p string, line int) {
	if f.source == nil {
		return
	}
	f.ReturnToTree()
	ctx, cancel := context.WithCancel(f.ctx)
	f.stopRead = cancel
	root := f.source
	f.Last = p
	f.Preview.Set(&FilePreview{Path: p, Notice: "正在读取…"})
	go func() {
		data, err := root.ReadPreview(ctx, p)
		f.post(func() {
			if ctx.Err() != nil {
				return
			}
			v := &FilePreview{Path: p, Line: line}
			if err != nil {
				if errors.Is(err, ws.ErrRootChanged) {
					f.Review.FilesTab()
					f.revoked = true
					f.Dispose()
					f.cache = nil
					f.bump()
					f.Message.Set(err.Error())
					f.Preview.Set(nil)
					return
				}
				v.Notice = "无法预览：" + err.Error()
			} else {
				v.Data = &data
				if data.Text == "" {
					v.Notice = "空文件"
				}
				if data.Truncated {
					v.Notice = fmt.Sprintf("仅显示前 %d 行（限制 %s）", data.Lines, data.Reason)
				}
				if line < 0 || line > data.Lines {
					v.Notice += " 行号无效或超出可见范围"
					v.Line = 0
				}
			}
			f.Preview.Set(v)
		})
	}()
}
