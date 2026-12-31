package state

import (
	"context"
	"errors"
	"github.com/egoist/mygo/ui"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
)

type FileTarget struct{ Session, Dir string }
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
	Expanded *ui.Set[string]
	Selected *ui.Signal[string]
}
type Files struct {
	*fileMemory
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
	return &Files{Active: ui.NewSignal(false), Confirm: ui.NewSignal(false), Local: ui.NewSignal(false), Message: ui.NewSignal(""), revision: ui.NewSignal(0), history: make(map[FileTarget]*fileMemory), post: ui.Current().Post, open: func(p string) (fileSource, error) { return ws.Open(p) }}
}
func (f *Files) Dispose() {
	if f.cancel != nil {
		f.cancel()
	}
	f.source = nil
}
func (f *Files) Exit() { f.Dispose(); f.Active.Set(false) }
func (f *Files) Start(t FileTarget, confirmed bool) {
	f.Dispose()
	f.Target = t
	m := f.history[t]
	if m == nil {
		m = &fileMemory{ui.NewSet[string](), ui.NewSignal("")}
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
		f.post(func() {
			if ctx.Err() != nil {
				return
			}
			if e != nil {
				f.Message.Set("目录不可用，请返回对话重新选择：" + e.Error())
				return
			}
			f.Message.Set("")
			f.source = root
			f.Load(".")
		})
		if e == nil {
			<-ctx.Done()
			root.Close()
		}
	}()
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
func (f *Files) Refresh() {
	if f.source == nil {
		return
	}
	f.cache = make(map[string]*folder)
	f.Local.Set(false)
	f.Load(".")
}
func (f *Files) Load(p string) {
	ctx, root := f.ctx, f.source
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
					f.Dispose()
					f.cache = nil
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
