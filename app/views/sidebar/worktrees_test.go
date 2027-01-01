package sidebar

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type treeProjects struct {
	stubProjects
	registrations atomic.Int32
	before        func()
}

func (p *treeProjects) RegisterProject(string) error {
	if p.before != nil {
		p.before()
	}
	p.registrations.Add(1)
	return nil
}

func TestWorktreeDialog(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if out, e := exec.Command("git", "init", "-q", dir).CombinedOutput(); e != nil {
		t.Fatal(e, string(out))
	}
	p := &treeProjects{}
	p.groups = []projects.ProjectView{{Cwd: dir, Name: "project", Exists: true, Sessions: []session.Summary{{ID: "test", Title: "测试", Cwd: dir}}}}
	var opened, window string
	var fallback atomic.Bool
	sb := state.NewSidebarState(&stubRunner{}, p, state.SidebarOptions{SnapshotSession: func(string) (*runner.SessionSnapshot, error) {
		if fallback.Load() {
			return &runner.SessionSnapshot{Cwd: "/fallback"}, nil
		}
		return nil, runner.ErrSessionNotOpen
	}, OnOpenSession: func(id string, _ runner.OpenOptions) { opened = id }})
	sb.OpenWindow = func(path string) { window = path }
	tt := ui.NewTester(func() { ui.OnCleanup(sb.Dispose); View(sb, nil, Options{}) }, 800, 600)
	defer tt.Close()
	tt.Frame()
	show := func() {
		sb.ShowWorktrees(dir)
		waitFrame(t, tt, 15*time.Second, func() bool { return tt.HasText("打开会话 · 测试") }, "tree loaded")
	}
	show()
	for _, dark := range []bool{true, false} {
		tt.SetDark(dark)
		for _, z := range []float32{1.25, 1.5, 1} {
			tt.SetZoom(z)
			tt.Frame()
			if !tt.HasText(dir) {
				t.Fatal(tt.Texts())
			}
		}
	}
	if p.registrations.Load() != 0 {
		t.Fatal("registered during listing")
	}
	if e := tt.Click("在新窗口新建草稿"); e != nil {
		t.Fatal(e)
	}
	d := sb.Trees.Peek()
	sb.OpenWorktree(d, d.List.Peek().Trees[0], "", nil)
	waitFrame(t, tt, 15*time.Second, func() bool { return window == dir }, "new window")
	if p.registrations.Load() != 1 || opened != "" {
		t.Fatal("duplicate navigation")
	}
	show()
	if e := tt.Click("打开会话 · 测试"); e != nil {
		t.Fatal(e)
	}
	waitFrame(t, tt, 15*time.Second, func() bool { return opened == "test" }, "existing session")

	show()
	fallback.Store(true)
	opened = ""
	if e := tt.Click("打开会话 · 测试"); e != nil {
		t.Fatal(e)
	}
	waitFrame(t, tt, 15*time.Second, func() bool { return sb.Trees.Peek() != nil && sb.Trees.Peek().Error.Peek() != "" }, "reject fallback")
	if opened != "" || p.registrations.Load() != 2 {
		t.Fatal("wrong session opened")
	}
	window = ""
	moved := dir + "-moved"
	t.Cleanup(func() { os.Rename(moved, dir) })
	p.before = func() {
		if err := os.Rename(dir, moved); err != nil {
			t.Error(err)
		}
	}
	if e := tt.Click("在新窗口新建草稿"); e != nil {
		t.Fatal(e)
	}
	waitFrame(t, tt, 15*time.Second, func() bool { return sb.Trees.Peek() != nil && sb.Trees.Peek().Error.Peek() != "" }, "reject swapped path")
	if window != "" || p.registrations.Load() != 3 {
		t.Fatal("opened replaced directory")
	}
}

type createProjects struct {
	stubProjects
	beforeRegister func()
}

func (p *createProjects) RegisterCreated(gitx.Origin, func() error) error {
	p.beforeRegister()
	return errors.New("登记失败")
}

func TestCreateTreeRegistrationRecovery(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	parent, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "test"}} {
		if out, e := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); e != nil {
			t.Fatal(string(out), e)
		}
	}
	projects := &createProjects{beforeRegister: func() {
		if release, err := workspace.ReserveRemoval(); err == nil {
			release()
			t.Error("removal admitted between creation and registration")
		} else if !errors.Is(err, workspace.ErrRemoving) {
			t.Error(err)
		}
	}}
	sb := state.NewSidebarState(&stubRunner{}, projects, state.SidebarOptions{})
	sb.OpenTreeWindow = func(*state.TreeTarget) { t.Fatal("opened despite registration failure") }
	tt := ui.NewTester(func() { ui.OnCleanup(sb.Dispose); View(sb, nil, Options{}) }, 800, 600)
	defer tt.Close()
	tt.Frame()
	sb.ShowWorktrees(dir)
	d := sb.Trees.Peek()
	waitFrame(t, tt, 15*time.Second, func() bool { return d.List.Peek() != nil }, "load")
	if e := tt.Click("新建 Git 工作树…"); e != nil {
		t.Fatal(e)
	}
	d.Parent.Set(parent)
	d.Name.Set("second")
	d.Branch.Set("topic")
	tt.SetDark(true)
	tt.SetZoom(1.5)
	tt.Frame()
	sb.PlanTree(d)
	waitFrame(t, tt, 15*time.Second, func() bool { return d.Plan.Peek() != nil || d.Error.Peek() != "" }, "plan")
	if d.Plan.Peek() == nil || !tt.HasText("创建并在新窗口打开") {
		t.Fatal(tt.Texts())
	}
	sb.CreateTree(d)
	tt.Frame()
	if !tt.HasText("正在创建 Git 工作树并检出文件…") {
		t.Fatal(tt.Texts())
	}
	sb.CreateTree(d)
	waitFrame(t, tt, 30*time.Second, func() bool { return !d.Busy.Peek() }, "creation")
	if !strings.Contains(d.Error.Peek(), "打开已有工作树") || len(d.List.Peek().Trees) != 2 {
		t.Fatal(tt.Texts())
	}
}

type removalRunner struct{ stubRunner }

func (*removalRunner) DirectoryUses() ([]state.DirectoryUse, error) { return nil, nil }

func TestRemoveTreeConfirmation(t *testing.T) {
	ctx := t.Context()
	d, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	parent, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "base"}} {
		if out, e := exec.Command("git", append([]string{"-C", d}, args...)...).CombinedOutput(); e != nil {
			t.Fatal(string(out), e)
		}
	}
	root, e := workspace.Open(d)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	l, e := gitx.Worktrees(ctx, root)
	if e != nil {
		t.Fatal(e)
	}
	p, e := l.Plan(ctx, parent, "other", "topic")
	if e != nil {
		t.Fatal(e)
	}
	_, o, e := p.Create(ctx)
	if e != nil {
		t.Fatal(e)
	}
	store := session.NewMemoryStore()
	svc, e := projects.NewService(store, filepath.Join(t.TempDir(), "registry"))
	if e != nil {
		t.Fatal(e)
	}
	if e = svc.RegisterCreated(o, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = store.Create(session.Header{Version: session.SchemaVersion, ID: "history", Cwd: o.Path}); e != nil {
		t.Fatal(e)
	}
	sb := state.NewSidebarState(&removalRunner{}, svc, state.SidebarOptions{})
	var uses []state.DirectoryUse
	sb.WindowUses = func() ([]state.DirectoryUse, error) { return uses, nil }
	tt := ui.NewTester(func() { ui.OnCleanup(sb.Dispose); View(sb, nil, Options{}) }, 800, 600)
	defer tt.Close()
	tt.Frame()
	sb.ShowWorktrees(d)
	dialog := sb.Trees.Peek()
	waitFrame(t, tt, 20*time.Second, func() bool { return tt.HasText("检查并移除工作树…") }, "managed tree")
	inspect := func() {
		sb.InspectTree(dialog, dialog.List.Peek().Trees[1])
		waitFrame(t, tt, 25*time.Second, func() bool { return !dialog.Busy.Peek() }, "inspect")
		if dialog.Removal.Peek() == nil {
			t.Fatal(tt.Texts())
		}
	}
	inspect()
	for _, dark := range []bool{true, false} {
		tt.SetDark(dark)
		for _, z := range []float32{1.25, 1.5, 1} {
			tt.SetZoom(z)
			tt.Frame()
			if !tt.HasText(o.Path) || !tt.HasText("确认移除工作树") {
				t.Fatal(tt.Texts())
			}
		}
	}
	if e = tt.Click("取消"); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(o.Path); e != nil {
		t.Fatal(e)
	}
	inspect()
	uses = []state.DirectoryUse{{Path: o.Path, Reason: "隐藏窗口的草稿"}}
	sb.RemoveTree(dialog)
	waitFrame(t, tt, 15*time.Second, func() bool { return !dialog.Busy.Peek() }, "occupied")
	if !strings.Contains(dialog.Error.Peek(), "隐藏窗口") {
		t.Fatal(tt.Texts())
	}
	uses = nil
	inspect()
	sb.RemoveTree(dialog)
	waitFrame(t, tt, 30*time.Second, func() bool { return sb.Trees.Peek() != dialog || !dialog.Busy.Peek() }, "remove")
	if _, e = os.Stat(o.Path); !os.IsNotExist(e) {
		t.Fatal(e, tt.Texts())
	}
	groups, e := svc.List(ctx)
	if e != nil || len(groups) != 1 || groups[0].Exists || len(groups[0].Sessions) != 1 || groups[0].Cwd != o.Path {
		t.Fatal(groups, e)
	}
}
