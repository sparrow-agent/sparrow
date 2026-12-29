package settings

import (
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

type SystemControls struct {
	Packaged                                        bool
	Login                                           *ui.Signal[bool]
	SetLogin                                        func(bool)
	Key                                             *ui.Signal[ui.KeyShortcut]
	SetKey                                          func(string)
	ShortcutHint, NotificationHint                  *ui.Signal[string]
	Notifications, Approvals, Failures, Completions *ui.Signal[bool]
	SaveNotifications                               func()
}

func (s *SystemControls) render(st *state.SettingsState) {
	if s == nil {
		return
	}
	ui.Switch(s.Login, "登录时启动 Sparrow").Disabled(func() bool { return !s.Packaged || st.Saving.Get() }).OnChange(func() { s.SetLogin(s.Login.Peek()) })
	if !s.Packaged {
		ui.Text("安装打包版后可设置登录启动。").Style(theme.TypeMeta)
	}
	ui.Text("显示或隐藏 Sparrow").Style(theme.TypeSection)
	ui.ShortcutRecorder(s.Key).Label("显示或隐藏 Sparrow 快捷键").Placeholder("录制快捷键").Disabled(st.Saving.Get).OnChange(func() { s.SetKey(s.Key.Peek().Accelerator()) })
	ui.Text("清空快捷键可停用全局唤起。").Style(theme.TypeMeta)
	ui.Show(func() bool { return s.ShortcutHint.Get() != "" }, func() { ui.Text(s.ShortcutHint.Get).Style(theme.Body) })
	ui.Text("系统通知").Style(theme.TypeSection)
	ui.Switch(s.Notifications, "允许通知").Disabled(st.Saving.Get).OnChange(s.SaveNotifications)
	for _, row := range []struct {
		value *ui.Signal[bool]
		label string
	}{{s.Approvals, "等待审批"}, {s.Failures, "任务失败"}, {s.Completions, "任务完成"}} {
		ui.Switch(row.value, row.label).Disabled(func() bool { return st.Saving.Get() || !s.Notifications.Get() }).OnChange(s.SaveNotifications)
	}
	ui.Show(func() bool { return s.NotificationHint.Get() != "" }, func() { ui.Text(s.NotificationHint.Get).Style(theme.Body) })
}
