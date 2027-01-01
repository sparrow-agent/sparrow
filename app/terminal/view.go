package terminal

import (
	"errors"
	"fmt"

	native "github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// View can be unmounted without terminating the tab. The owner supplies
// retry and close to re-read the session and coordinate tab removal.
func (t *Tab) View(retry, closeTab func()) {
	// Keep focus on the stable host during library loading. If the user
	// moves to another field, a late PTY must not take their keystrokes.
	c := ui.Current()
	host := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Focusable()
	if !c.FocusInOverlay() {
		host.Focus()
	}
	host.Children(func() {
		ui.DynamicOn(t.State.Get, func(state State) {
			if state.Phase == Running {
				view := native.View(state.Terminal).Style(s.Width(s.Fill), s.Height(s.Fill))
				if host.Focused() && !c.FocusInOverlay() {
					view.Focus()
				}
				return
			}
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).Children(func() {
				switch state.Phase {
				case Starting:
					ui.Text("正在启动终端，首次加载可能需要下载终端库…")
					ui.Button("取消启动").OnClick(closeTab)
				case Closing:
					ui.Text("正在关闭终端…")
				case Exited:
					ui.Text(fmt.Sprintf("Shell 已退出，退出码 %d", state.ExitCode))
					if state.ExitCode == 126 {
						ui.Text("请检查 Shell 执行权限或终端进程身份。")
					}
					if state.ExitCode == 125 {
						ui.Text("请检查会话目录是否已变更。")
					}
				case Failed:
					ui.Text("终端启动失败")
				}
				if state.Err != nil {
					ui.Text(state.Err.Error()).Selectable().Style(s.BreakAll(true))
				}
				if state.Phase == Failed || state.Phase == Exited {
					ui.Row().Style(s.Gap(8)).Children(func() {
						ui.Button("关闭终端").OnClick(closeTab)
						if !errors.Is(state.Err, errRestart) {
							ui.Button("重新启动").OnClick(func() { host.Focus(); retry() })
						}
					})
				}
			})
		})
	})
}
