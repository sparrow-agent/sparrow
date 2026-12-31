package shell

import (
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/shellenv"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectBrowser(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	dir := t.TempDir()
	file := filepath.Join(dir, "中文 test.go")
	if err := os.WriteFile(file, []byte("package hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var a *state.AppStore
	tt := ui.NewTester(View(nil, stubAppRunner{}, stubProjects{}, config.Config{}, config.NewCatalog(nil), nil, shellenv.ProbeResult{}, Options{Configure: func(app *state.AppStore, _ *ui.Context) { a = app }}), 1440, 900)
	defer tt.Close()
	tt.Frame()
	a.Composer.SetDraftCwd(dir)
	a.Composer.Draft.Set("原草稿")
	tt.Frame()
	if e := tt.Click("工作区"); e != nil {
		t.Fatal(e, tt.Texts())
	}
	waitShell(t, tt, func() bool { return tt.HasText("中文 test.go") }, "file")
	rect, ok := tt.Find("中文 test.go")
	if !ok {
		t.Fatal(tt.Texts())
	}
	if e := tt.Click("中文 test.go"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	tt.ClickCount(ui.Point{X: rect.X + 4, Y: rect.Y + 4}, 2)
	waitShell(t, tt, func() bool { return tt.HasText("重新读取") && !tt.HasText("正在读取…") }, "preview")
	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		for _, zoom := range []float32{1, 1.25, 1.5} {
			tt.SetZoom(zoom)
			tt.Frame()
			if !tt.HasText("返回对话") {
				t.Fatal(tt.Texts())
			}
		}
	}
	tt.SetZoom(1)
	tt.Resize(1024, 700)
	tt.Frame()
	tt.Resize(800, 600)
	tt.Frame()
	if e := tt.Click("返回文件"); e != nil {
		t.Fatal(e, tt.Texts())
	}
	if e := tt.Click("返回对话"); e != nil {
		t.Fatal(e, tt.Texts())
	}
	tt.Frame()
	if a.Composer.Draft.Peek() != "原草稿" {
		t.Fatal("draft lost")
	}
	if len(tt.OwnedWrites()) != 0 || len(tt.Untracked()) != 0 {
		t.Fatal(tt.OwnedWrites(), tt.Untracked())
	}
}
