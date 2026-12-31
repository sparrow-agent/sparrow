package shell

import (
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/shellenv"
	"github.com/sparrow-agent/sparrow/core/timeline"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestReviewWorkspace(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(out))
		}
	}
	write := func(v string) {
		if e := os.WriteFile(filepath.Join(dir, "demo.txt"), []byte(v), 0600); e != nil {
			t.Fatal(e)
		}
	}
	git("init", "-q")
	write("base")
	git("add", ".")
	git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "-qm", "base")
	write("staged")
	git("add", ".")
	write("work")
	var app *state.AppStore
	snap := &runner.SessionSnapshot{SessionID: "s1", Cwd: dir, Status: runner.SessionStatus{SessionID: "s1", State: runner.StateIdle}, Timeline: timeline.Snapshot{Items: []timeline.Item{{ID: "tool:c", Kind: timeline.ItemToolCall, ToolCall: &timeline.ToolCallItem{ToolName: "edit", ToolCallID: "c", Status: timeline.ToolCompleted, ResultMatched: true, Arguments: []byte(`{"path":"demo.txt"}`)}}}}}
	tt := ui.NewTester(View(nil, stubAppRunner{openSnap: snap}, stubProjects{}, config.Config{}, config.NewCatalog(nil), nil, shellenv.ProbeResult{}, Options{Configure: func(a *state.AppStore, _ *ui.Context) { app = a }}), 1440, 900)
	defer tt.Close()
	tt.Frame()
	app.Composer.SetDraftCwd(dir)
	tt.Frame()
	click := func(n string) {
		t.Helper()
		if e := tt.Click(n); e != nil {
			t.Fatal(e, tt.Texts())
		}
		tt.Frame()
	}
	wait := func(n string) {
		t.Helper()
		for until := time.Now().Add(15 * time.Second); time.Now().Before(until); {
			tt.Frame()
			if tt.HasText(n) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(n, tt.Texts())
	}
	click("工作区")
	click("变更")
	wait("MM  demo.txt")
	click("MM  demo.txt")
	for _, group := range []string{"", "已暂存 (1)", "未暂存 (1)"} {
		if group != "" {
			click(group)
		}
		wait("只读差异，新增 1 行，删除 1 行")
	}
	click("切换统一")
	tt.SetDark(true)
	tt.Resize(1024, 700)
	tt.Resize(800, 600)
	tt.Frame()
	for _, z := range []float32{1.25, 1.5, 1} {
		tt.SetZoom(z)
		tt.Frame()
		if !tt.HasText("返回变更") {
			t.Fatal(tt.Texts())
		}
	}
	tt.SetDark(false)
	click("返回变更")
	click("返回对话")
	tt.Resize(1440, 900)
	tt.Frame()
	write("base")
	wait("Hello Sparrow")
	click("Hello Sparrow")
	wait("查看当前变更")
	click("查看当前变更")
	wait("Git 规范化后无净变化")
	click("刷新变更")
	wait("Git 规范化后无净变化")
	click("已暂存 (1)")
	wait("只读差异，新增 1 行，删除 1 行")
	click("返回对话")
	tt.Frame()
	wait("查看当前变更")
	if len(tt.OwnedWrites()) != 0 || len(tt.Untracked()) != 0 {
		t.Fatal(tt.OwnedWrites(), tt.Untracked())
	}
}
