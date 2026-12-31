package sidebar

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/projects"
	"github.com/sparrow-agent/sparrow/core/runner"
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
