package desktop

import (
	"fmt"
	"github.com/egoist/mygo"
	"github.com/sparrow-agent/sparrow/core/runner"
)

func (d *desktop) confirm(parent *mygo.Window, title, detail, action string) bool {
	if d.confirming {
		return false
	}
	d.confirming = true
	defer func() { d.confirming = false }()
	result, err := mygo.Dialog.Message(mygo.MessageOptions{Parent: parent, Message: title, Detail: detail, Buttons: []string{"取消", action}, DefaultButton: 0, CancelButton: 0, DestructiveButtons: []int{1}})
	return err == nil && result.Button == 1
}

func (d *desktop) closeWork(w *workspace, ev *mygo.CloseEvent) {
	if ev.Quitting {
		return
	}
	if d.confirming {
		ev.PreventDefault()
		return
	}
	if len(d.windows) == 1 {
		ev.PreventDefault()
		if d.opts.Prefs.Get().CloseToTray {
			w.win.Hide()
		} else {
			mygo.App.Quit()
		}
		return
	}
	if w.store != nil && w.store.Composer.HasUnsent() && !d.confirm(w.win, "关闭这个窗口？", "此窗口所有会话的未发送文字和附件将丢失。运行中的任务会继续。", "丢弃并关闭") {
		ev.PreventDefault()
	}
}

func (d *desktop) beforeQuit(ev *mygo.QuitEvent) {
	if ev.SessionEnding {
		if cancel, ok := d.opts.Runner.(interface{ CancelAll() }); ok {
			cancel.CancelAll()
		}
		return
	}
	if d.confirming {
		ev.PreventDefault()
		return
	}
	if e := d.editor; e != nil && e.st != nil && (e.st.DefaultsDirty.Peek() || e.nav.Busy()) {
		ev.PreventDefault()
		focus(e.win)
		e.post(func() {
			e.nav.Leave(func() { e.ctx.Toast("设置已处理，请再次选择退出或在更新窗口重新启动。") })
		})
		return
	}
	var drafts, running, approvals, compacting int
	for _, w := range d.windows {
		if w.store != nil && w.store.Composer.HasUnsent() {
			drafts++
		}
	}
	for _, st := range d.opts.Runner.ActiveStatuses() {
		approvals += st.PendingApprovals
		switch st.State {
		case runner.StateRunning, runner.StateAwaitingApproval:
			running++
		case runner.StateCompacting:
			compacting++
		}
	}
	if drafts+running+approvals+compacting > 0 {
		detail := fmt.Sprintf("将中断 %d 个运行任务、%d 个压缩任务，取消 %d 项待审批，并丢弃 %d 个窗口中的未发送文字和附件。", running, compacting, approvals, drafts)
		if d.opts.Updater != nil && d.opts.Updater.Installed() {
			detail += " 更新已安装，取消后仍会在下次启动生效。可通过“检查更新…”再次重新启动。"
		}
		if !d.confirm(nil, "退出 Sparrow？", detail, "中断并退出") {
			ev.PreventDefault()
			return
		}
	}
	d.ending = true
}
