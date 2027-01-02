package shell

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/schedule"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

func TestSchedulePage(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	jobs, err := schedule.Open(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	dir, err := schedule.ConfirmDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = jobs.Create(schedule.Config{Name: "日报", Directory: dir, Model: "demo", Provider: "test", Prompt: "看看变更", Plan: schedule.Plan{Frequency: schedule.Hourly}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var a *state.AppStore
	tt := ui.NewTester(View(nil, stubAppRunner{}, stubProjects{}, config.Config{Models: []config.ModelEntry{{ID: "demo", Provider: "test"}}}, config.NewCatalog(nil), nil, shellenv.ProbeResult{}, Options{Configure: func(app *state.AppStore, _ *ui.Context) { a = app; app.Schedules = jobs }}), 1280, 840)
	defer tt.Close()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(label, err, tt.Texts())
		}
		tt.Frame()
	}
	tt.Frame()
	a.Composer.Draft.Set("keep")
	click("定时任务")
	waitShell(t, tt, func() bool { return tt.HasText("日报") }, "tasks")
	click("日报")
	click("停用")
	waitShell(t, tt, func() bool { return tt.HasText("启用") }, "disable")
	click("编辑")
	click("预览并确认")
	waitShell(t, tt, func() bool { return tt.HasText("确认保存") }, "confirm")
	for _, dark := range []bool{true, false} {
		tt.SetDark(dark)
		for _, zoom := range []float32{1, 1.25, 1.5} {
			tt.SetZoom(zoom)
			tt.Resize(800, 600)
			tt.Frame()
			if !tt.HasText("确认保存") {
				t.Fatal(tt.Texts())
			}
		}
	}
	tt.SetZoom(1)
	tt.Resize(1280, 840)
	tt.Frame()
	click("确认保存")
	waitShell(t, tt, func() bool { return tt.HasText("删除") }, "saved")
	listBefore, err := jobs.List()
	if err != nil || len(listBefore) != 1 {
		t.Fatal(err, listBefore)
	}
	other := listBefore[0].Config
	other.Name = "另一任务"
	b, err := jobs.Create(other)
	if err != nil {
		t.Fatal(err)
	}
	click("编辑")
	click("任务名称")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("已修改")
	a.OpenSchedule(b.ID)
	tt.Frame()
	click("预览并确认")
	waitShell(t, tt, func() bool { return tt.HasText("确认保存") }, "second preview")
	click("确认保存")
	waitShell(t, tt, func() bool { return tt.HasText("另一任务") && tt.HasText("删除") }, "notification after save")
	saved, err := jobs.Get(listBefore[0].ID)
	if err != nil || saved.Name != "已修改" {
		t.Fatal(err, saved)
	}
	click("编辑")
	a.OpenSchedule(saved.ID)
	tt.Frame()
	click("取消编辑")
	waitShell(t, tt, func() bool { return tt.HasText("已修改") && tt.HasText("删除") }, "notification after cancel")
	if err := jobs.Delete(b.ID); err != nil {
		t.Fatal(err)
	}
	click("删除")
	click("确认删除")
	waitShell(t, tt, func() bool { return tt.HasText("还没有定时任务。选择「新建任务」开始。") }, "delete")
	a.Composer.DraftCwd.Set(dir.Path)
	a.Composer.DraftCwdIsFallback.Set(false)
	tt.Resize(1280, 1150)
	tt.Frame()
	click("新建任务")
	click("任务名称")
	tt.Type("新任务")
	tt.Key(ui.Ctrl, ui.KeyBackquote)
	tt.Frame()
	if !a.ScheduleVisible.Peek() || !tt.HasText("预览并确认") {
		t.Fatal("terminal without session hid task form")
	}
	click("提示词")
	tt.Type("send raw")
	{
		click("IANA 时区，如 Asia/Shanghai 或 UTC")
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type("UTC")
	}
	click("预览并确认")
	waitShell(t, tt, func() bool { return tt.HasText("确认保存") }, "create preview")
	click("确认保存")
	waitShell(t, tt, func() bool { return tt.HasText("新任务") && tt.HasText("删除") && !tt.HasText("确认保存") }, "created")
	list, err := jobs.List()
	if err != nil || len(list) != 1 || list[0].Enabled || list[0].Prompt != "send raw" {
		t.Fatal(list, err)
	}
	click("返回会话")
	if a.Composer.Draft.Peek() != "keep" {
		t.Fatal("draft lost")
	}
}

func TestScheduleTwoWindows(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	jobs, err := schedule.Open(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	dir, err := schedule.ConfirmDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	view := func() *ui.Tester {
		tt := ui.NewTester(View(nil, stubAppRunner{}, stubProjects{}, config.Config{}, config.NewCatalog(nil), nil, shellenv.ProbeResult{}, Options{Configure: func(a *state.AppStore, _ *ui.Context) { a.Schedules = jobs }}), 1240, 850)
		tt.Frame()
		if err := tt.Click("定时任务"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		return tt
	}
	first := view()
	defer first.Close()
	second := view()
	defer second.Close()
	task, err := jobs.Create(schedule.Config{Name: "两个窗口", Directory: dir, Model: "demo", Provider: "test", Prompt: "检查项目", Plan: schedule.Plan{Frequency: schedule.Hourly}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []*ui.Tester{first, second} {
		waitShell(t, tt, func() bool { return tt.HasText("两个窗口") }, "shared")
		if err := tt.Click("两个窗口"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if err := jobs.SetEnabled(task.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []*ui.Tester{first, second} {
		waitShell(t, tt, func() bool { return tt.HasText("停用") }, "enabled")
		if len(tt.OwnedWrites()) > 0 {
			t.Fatal(tt.OwnedWrites())
		}
	}
}

// Real SDK session and history, with inference isolated to a local fixture.
func TestScheduledHistoryNavigation(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"model\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config.Config{Provider: "openai", Model: "fixture", Models: []config.ModelEntry{{Provider: "openai", ID: "fixture", Protocol: "openai", BaseURL: srv.URL + "/v1", Credential: "test"}}}
	creds := config.NewMemoryCredentialManager()
	if err := creds.Set("test", "fixture-key"); err != nil {
		t.Fatal(err)
	}
	cat := config.NewCatalog(cfg.Models)
	mgr, err := runner.NewManager(runner.Options{SessionStore: session.NewMemoryStore(), ConfigStore: config.NewMemoryStore(cfg), Catalog: cat, Credentials: creds})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close(context.Background())
	jobs, err := schedule.Open(schedule.SessionExecutor(mgr))
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	dir, err := schedule.ConfirmDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j, err := jobs.Create(schedule.Config{Name: "历史跳转", Directory: dir, Provider: "openai", Model: "fixture", Prompt: "@missing", Plan: schedule.Plan{Frequency: schedule.Hourly}})
	if err != nil {
		t.Fatal(err)
	}
	if err = jobs.RunCurrent(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	j, err = jobs.Get(j.ID)
	if err != nil || len(j.History) != 1 || j.History[0].SessionID == "" {
		t.Fatal(j, err)
	}
	var a *state.AppStore
	tt := ui.NewTester(View(nil, mgr, stubProjects{}, cfg, cat, nil, shellenv.ProbeResult{}, Options{Configure: func(app *state.AppStore, _ *ui.Context) { a = app; app.Schedules = jobs }}), 1280, 950)
	defer tt.Close()
	tt.Frame()
	a.OpenSchedule(j.ID)
	waitShell(t, tt, func() bool { return tt.HasText("打开会话") }, "history")
	if err = tt.Click("打开会话"); err != nil {
		t.Fatal(err)
	}
	waitShell(t, tt, func() bool { return a.Chat.SessionID.Peek() == j.History[0].SessionID }, "open result")
}
