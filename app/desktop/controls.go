package desktop

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/views/settings"
	"github.com/sparrow-agent/sparrow/core/prefs"
)

func (d *desktop) controls(e *editor) *settings.SystemControls {
	p := d.opts.Prefs.Get()
	key, _ := ui.ParseKeyShortcut(d.shortcut)
	s := &settings.SystemControls{
		Packaged: mygo.App.IsPackaged(),
		Login:    ui.NewSignal(mygo.App.IsPackaged() && mygo.App.OpenAtLogin()),
		Key:      ui.NewSignal(key), ShortcutHint: ui.NewSignal(d.shortcutError),
		NotificationHint: e.notificationHint,
		Notifications:    ui.NewSignal(p.NotificationsEnabled), Approvals: ui.NewSignal(p.NotifyOnApproval), Failures: ui.NewSignal(p.NotifyOnError), Completions: ui.NewSignal(p.NotifyOnComplete),
	}
	s.SetLogin = func(enabled bool) {
		if !s.Packaged {
			return
		}
		err := mygo.App.SetOpenAtLogin(enabled)
		actual := mygo.App.OpenAtLogin()
		s.Login.Set(actual)
		if err != nil || actual != enabled {
			e.ctx.Toast("登录启动未生效，请在系统设置的登录项中检查。")
		}
	}
	s.SaveNotifications = func() {
		enabled, approval, failure, complete := s.Notifications.Peek(), s.Approvals.Peek(), s.Failures.Peek(), s.Completions.Peek()
		d.savePreference(e, func(p *prefs.Preferences) {
			p.NotificationsEnabled = enabled
			p.NotifyOnApproval = approval
			p.NotifyOnError = failure
			p.NotifyOnComplete = complete
		})
	}
	s.SetKey = func(key string) {
		if e.st.Saving.Peek() {
			k, _ := ui.ParseKeyShortcut(d.shortcut)
			s.Key.Set(k)
			return
		}
		old := d.shortcut
		restore := func(msg string) {
			if !d.register(old) || (old == "" && d.opts.Prefs.Get().GlobalShortcut != "") {
				msg = "原快捷键恢复失败，当前未注册。请重新录制。"
			}
			d.shortcutError = msg
			k, _ := ui.ParseKeyShortcut(d.shortcut)
			s.Key.Set(k)
			s.ShortcutHint.Set(msg)
		}
		if !d.register(key) {
			restore("无法注册快捷键，请检查是否已被占用。")
			return
		}
		e.st.Saving.Set(true)
		go func() {
			err := d.opts.Prefs.Update(func(p *prefs.Preferences) { p.GlobalShortcut = key })
			e.post(func() {
				e.st.Saving.Set(false)
				if err != nil {
					restore("无法保存快捷键，已恢复原设置。")
					return
				}
				d.shortcutError = ""
				s.ShortcutHint.Set("")
			})
		}()
	}
	return s
}
