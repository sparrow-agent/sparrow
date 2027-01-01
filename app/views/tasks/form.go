package tasks

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/core/schedule"
)

type form struct {
	previous                                                *schedule.Task
	reselected                                              bool
	name, path, model, prompt, frequency, daily, cron, zone *ui.Signal[string]
	enabled                                                 *ui.Signal[bool]
	preview                                                 *ui.Signal[*confirmation]
}

type confirmation struct {
	config schedule.Config
	ticket schedule.Confirmation
}

func (p *Page) edit(t *schedule.Task) {
	zone := time.Now().Location().String()
	if zone == "Local" {
		zone = ""
	}
	c := schedule.Config{Plan: schedule.Plan{Frequency: schedule.Daily, Hour: 9, TimeZone: zone}}
	c.Directory.Path = p.app.Chat.Cwd.Peek()
	if c.Directory.Path == "" && !p.app.Composer.DraftCwdIsFallback.Peek() {
		c.Directory.Path = p.app.Composer.DraftCwd.Peek()
	}
	if t != nil {
		c = t.Config
	}
	label := ""
	for i, m := range p.app.Composer.AvailableModels.Peek() {
		if (t == nil && i == 0 && m.Provider != "") || (c.Provider == m.Provider && c.Model == m.ID) {
			label = m.Provider + " / " + m.ID
			break
		}
	}
	p.message.Set("")
	p.draft.Set(&form{
		previous: t,
		name:     ui.NewSignal(c.Name),
		path:     ui.NewSignal(c.Directory.Path), model: ui.NewSignal(label),
		prompt: ui.NewSignal(c.Prompt), frequency: ui.NewSignal(string(c.Plan.Frequency)),
		daily: ui.NewSignal(fmt.Sprintf("%02d:%02d", c.Plan.Hour, c.Plan.Minute)), cron: ui.NewSignal(c.Plan.Cron), zone: ui.NewSignal(c.Plan.TimeZone),
		enabled: ui.NewSignal(c.Enabled), preview: ui.NewSignal[*confirmation](nil)})
}

func (p *Page) prepare(f *form) {
	plan := schedule.Plan{Frequency: schedule.Frequency(f.frequency.Peek())}
	switch plan.Frequency {
	case schedule.Daily:
		at, err := time.Parse("15:04", f.daily.Peek())
		if err != nil {
			p.message.Set("请按 09:30 的格式填写每日时间")
			return
		}
		plan.Hour, plan.Minute = at.Hour(), at.Minute()
		plan.TimeZone = strings.TrimSpace(f.zone.Peek())
	case schedule.Custom:
		plan.Cron = strings.Join(strings.Fields(f.cron.Peek()), " ")
		plan.TimeZone = strings.TrimSpace(f.zone.Peek())
	}
	c := schedule.Config{Name: strings.TrimSpace(f.name.Peek()), Prompt: f.prompt.Peek(), Plan: plan, Enabled: f.enabled.Peek()}
	for _, m := range p.app.Composer.AvailableModels.Peek() {
		if f.model.Peek() == m.Provider+" / "+m.ID {
			c.Provider, c.Model = m.Provider, m.ID
			break
		}
	}
	if c.Name == "" || strings.TrimSpace(c.Prompt) == "" || c.Provider == "" || c.Model == "" {
		p.message.Set("请填写名称和提示词，并选择提供商明确的模型")
		return
	}
	path := f.path.Peek()
	selected := f.reselected
	confirm := &confirmation{}
	p.work(func() error {
		d, err := schedule.ConfirmDirectory(path)
		if err != nil {
			return errors.New("请重新选择有效的项目目录")
		}
		if !selected && f.previous != nil && f.previous.Directory.Path == path && f.previous.Directory != d {
			return schedule.ErrDirectory
		}
		c.Directory = d
		confirm.config = c
		confirm.ticket, err = p.jobs.PreviewEdit(f.previous, c)
		return err

	}, func() { f.preview.Set(confirm) })
}

func (p *Page) save(f *form, v *confirmation) {
	if p.busy.Peek() || p.app.Draining.Peek() {
		return
	}
	var task schedule.Task
	p.saving = true
	p.work(func() error {
		var err error
		task, err = p.jobs.Save(v.ticket)
		return err
	}, func() { p.finishEdit(task.ID) })
}

func (p *Page) finishEdit(id string) {
	if p.pending != "" {
		id = p.pending
		p.pending = ""
	}
	p.draft.Set(nil)
	p.selected.Set(id)
	p.message.Set("")
}

func (p *Page) trackInput(input editorInput) {
	if p.inputs == nil {
		p.inputs = make(map[editorInput]bool)
	}
	p.inputs[input] = true
	ui.OnCleanup(func() { delete(p.inputs, input) })
}

// Composing also covers menu commands that bypass normal text key dispatch.
func (p *Page) Composing() bool {
	for input := range p.inputs {
		if input.Focused() && input.Composing() {
			return true
		}
	}
	return false
}

func (p *Page) editor(f *form) {
	field := func(name string, value *ui.Signal[string]) {
		ui.Text(name)
		input := ui.TextInput(value)
		p.trackInput(input)
		input.Label(name).Disabled(p.busy)
	}
	ui.Show(func() bool { return f.preview.Get() == nil }, func() {
		field("任务名称", f.name)
		ui.Text("项目目录")
		ui.Text(f.path)
		components.ActionButton("选择项目目录…", components.VariantSecondary, func() {
			var chosen string
			p.work(func() error {
				dir, err := p.pick("选择定时任务目录")
				if err != nil {
					return errors.New("无法选择项目目录")
				}
				chosen = dir
				return nil
			}, func() {
				if chosen != "" {
					f.reselected = true
					f.path.Set(chosen)
				}
			})
		}).Disabled(p.busy)
		ui.Text("模型")
		ui.Select(f.model, func() []string {
			var labels []string
			for _, m := range p.app.Composer.AvailableModels.Get() {
				if m.Provider != "" {
					labels = append(labels, m.Provider+" / "+m.ID)
				}
			}
			return labels
		}).Label("任务模型").Disabled(p.busy)
		ui.Text("提示词 · 作为纯文本发送")
		input := ui.TextArea(f.prompt)
		p.trackInput(input)
		input.Lines(3, 8).Label("提示词").Disabled(p.busy)
		ui.SelectNamed(f.frequency, []string{"hourly", "daily", "custom"}, func(v string) string {
			return map[string]string{"hourly": "每隔 1 小时", "daily": "每天", "custom": "自定义 Cron"}[v]
		}).Label("周期").Disabled(p.busy)
		ui.Show(func() bool { return f.frequency.Get() == "daily" }, func() { field("每日时间（HH:MM）", f.daily) })
		ui.Show(func() bool { return f.frequency.Get() == "custom" }, func() { field("五段 Cron（分 时 日 月 周）", f.cron) })
		ui.Show(func() bool { return f.frequency.Get() != "hourly" }, func() { field("IANA 时区，如 Asia/Shanghai 或 UTC", f.zone) })
		ui.Checkbox(f.enabled, "启用定时执行").Disabled(p.busy)
		components.ActionButton("预览并确认", components.VariantPrimary, func() { p.prepare(f) }).Disabled(p.busy)
	})
	ui.For(func() []*confirmation {
		if v := f.preview.Get(); v != nil {
			return []*confirmation{v}
		}
		return nil
	}, func(v *confirmation) *confirmation { return v }, func(v *confirmation) {
		c := v.config
		heading("确认任务 · " + c.Name)
		ui.Text(c.Directory.Path)
		ui.Text(c.Provider + " / " + c.Model)
		ui.Text(c.Prompt)
		ui.Text(period(c.Plan))
		if c.Enabled {
			ui.Text("启用后预计执行时间")
		} else {
			ui.Text("保存为停用 · 以下为启用后的时间预览")
		}
		for _, at := range v.ticket.Times() {
			ui.Text(at.Format("2006-01-02 15:04:05 MST -0700"))
		}
		ui.Text("保存时跳过尚未领取的过期时刻。新设每小时间隔从保存时起算。")
		ui.Text("每次执行将新建会话，可能产生模型费用并调用工具。沿用目录信任与会话审批。隐藏窗口后仍会运行，完全退出后停止。")
		components.ActionButton("确认保存", components.VariantPrimary, func() { p.save(f, v) }).Disabled(p.busy)
		components.ActionButton("继续编辑", components.VariantSecondary, func() { f.preview.Set(nil) }).Disabled(p.busy)
	})
	components.ActionButton("取消编辑", components.VariantGhost, func() { p.finishEdit(p.selected.Peek()) }).Disabled(p.busy)
}
