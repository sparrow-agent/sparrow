// Package tasks presents the shared desktop scheduler in a workspace window.
package tasks

import (
	"context"
	"fmt"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
	"github.com/sparrow-agent/sparrow/app/components"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/runner"
	"github.com/sparrow-agent/sparrow/core/schedule"
)

type snapshot struct {
	tasks   []*schedule.Task
	stored  map[string]bool
	failure string
}

type editorInput interface {
	Focused() bool
	Composing() bool
}

type Page struct {
	inputs                    map[editorInput]bool
	saving                    bool
	pending                   string
	Active                    *ui.Signal[bool]
	app                       *state.AppStore
	jobs                      *schedule.Service
	ctx                       *ui.Context
	pick                      func(string) (string, error)
	data                      *ui.Signal[*snapshot]
	selected, filter, message *ui.Signal[string]
	busy                      *ui.Signal[bool]
	draft                     *ui.Signal[*form]
	deleting                  *ui.Signal[*schedule.Task]
}

func New(a *state.AppStore, pick func(string) (string, error)) *Page {
	p := &Page{
		app: a, jobs: a.Schedules, ctx: ui.Current(), pick: pick,
		Active: ui.NewSignal(false), data: ui.NewSignal[*snapshot](nil),
		selected: ui.NewSignal(""), filter: ui.NewSignal("全部"), message: ui.NewSignal(""),
		busy: ui.NewSignal(false), draft: ui.NewSignal[*form](nil), deleting: ui.NewSignal[*schedule.Task](nil)}
	if p.jobs == nil {
		return p
	}
	a.OpenSchedule = p.Open
	a.ScheduleVisible = p.Active
	a.ScheduleSaving = func() bool { return p.saving }
	a.ScheduleEditing = func() bool { return p.draft.Peek() != nil }
	ctx, cancel := context.WithCancel(context.Background())
	removed := make(chan struct{}, 1)
	// Only check stored sessions for the visible detail page. A background
	// tick must not replay every historical session in every window.
	selected := make(chan string, 1)
	ui.Watch(func() string {
		if !p.Active.Get() || p.draft.Get() != nil {
			return ""
		}
		return p.selected.Get()
	}, func(id, _ string) {
		select {
		case <-selected:
		default:
		}
		selected <- id
	})
	off := a.Runner.SubscribeGlobal(func(e runner.GlobalEvent) {
		if e.Deleted {
			select {
			case removed <- struct{}{}:
			default:
			}
		}
	})
	ui.OnCleanup(func() { off(); cancel() })
	go p.observe(ctx, removed, selected)
	return p
}

func (p *Page) observe(ctx context.Context, removed <-chan struct{}, selection <-chan string) {
	events, off := p.jobs.Subscribe()
	defer off()
	source, _ := p.app.Runner.(interface{ SessionStored(string) (bool, error) })
	var selected string
	for {
		select {
		case selected = <-selection:
		case <-ctx.Done():
			return
		case _, ok := <-events:
			if !ok {
				return
			}
		case <-removed:
		}
		list, err := p.jobs.List()
		data := &snapshot{stored: map[string]bool{}}
		if err != nil {
			data.failure = err.Error()
		}
		for _, task := range list {
			data.tasks = append(data.tasks, &task)
			if task.ID != selected {
				continue
			}
			for _, rec := range task.History {
				if ctx.Err() != nil {
					return
				}
				if id := rec.SessionID; id != "" && source != nil {
					if _, ok := data.stored[id]; !ok {
						data.stored[id], _ = source.SessionStored(id)
					}
				}
			}
		}
		p.ctx.Post(func() {
			if ctx.Err() == nil {
				p.data.Set(data)
			}
		})
	}
}

func (p *Page) Open(id string) {
	if id != "" && p.draft.Peek() != nil {
		p.pending = id
		p.ctx.Toast("已保留任务表单，完成或取消编辑后可查看通知对应的任务。")
	} else if p.draft.Peek() == nil {
		p.selected.Set(id)
	}
	p.Active.Set(true)
	p.message.Set("")
}

func (p *Page) work(fn func() error, success func()) {
	if p.busy.Peek() {
		return
	}
	p.busy.Set(true)
	p.message.Set("")
	go func() {
		err := fn()
		p.ctx.Post(func() {
			p.saving = false
			p.busy.Set(false)
			if err != nil {
				p.message.Set(err.Error())
				return
			}
			if success != nil {
				success()
			}
		})
	}()
}

func (p *Page) View() {
	ui.Column().Style(theme.Page, s.Padding(20), s.Gap(12)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
			components.ActionButton("返回会话", components.VariantGhost, func() { p.Active.Set(false) })
			ui.Text("定时任务").Style(s.FontSize(19), s.FontWeight(s.Semibold), s.Grow(1))
			components.ActionButton("新建任务", components.VariantPrimary, func() { p.edit(nil) }).Disabled(func() bool { return p.busy.Get() || p.draft.Get() != nil })
		})
		ui.Show(func() bool { return p.message.Get() != "" }, func() { ui.Text(p.message).Style(theme.BannerError) })
		ui.Show(func() bool { return p.data.Get() == nil }, func() { ui.Text("正在读取任务…") })
		ui.Show(func() bool { return p.data.Get() != nil && p.data.Get().failure != "" }, func() {
			ui.Text("无法读写定时任务，调度已暂停。请检查存储后重试。").Style(theme.BannerError)
			components.ActionButton("重试", components.VariantSecondary, func() { p.work(p.jobs.Retry, nil) }).Disabled(p.busy)
		})
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(0, 6, 24, 0)).Children(func() {
				ui.Show(func() bool { return p.draft.Get() == nil }, func() {
					ui.Show(func() bool { return p.selected.Get() == "" }, p.list)
					ui.Show(func() bool { return p.selected.Get() != "" }, p.detail)
				})
				ui.For(func() []*form {
					if f := p.draft.Get(); f != nil {
						return []*form{f}
					}
					return nil
				}, func(f *form) *form { return f }, p.editor)
			})
		})
	})
	ui.DialogFor(p.deleting, func(t *schedule.Task, panel ui.Element) {
		panel.Style(s.Width(420), s.MaxWidth(s.Percent(90)), s.Padding(20), s.Gap(12)).Children(func() {
			ui.Text("删除「" + t.Name + "」及其历史记录？已生成的会话将保留。")
			components.ActionButton("取消", components.VariantSecondary, func() { p.deleting.Set(nil) })
			components.ActionButton("确认删除", components.VariantDanger, func() {
				p.deleting.Set(nil)
				p.work(func() error { return p.jobs.DeleteCurrent(*t) }, func() { p.selected.Set("") })
			})
		})
	})
}

func (p *Page) list() {
	ui.Select(p.filter, []string{"全部", "已启用", "已停用", "运行中"}).Label("筛选任务")
	rows := func() []*schedule.Task {
		data := p.data.Get()
		if data == nil {
			return nil
		}
		filter := p.filter.Get()
		var rows []*schedule.Task
		for _, t := range data.tasks {
			if filter == "全部" || filter == "已启用" && t.Enabled || filter == "已停用" && !t.Enabled || filter == "运行中" && t.Running {
				rows = append(rows, t)
			}
		}
		return rows
	}
	ui.Show(func() bool { d := p.data.Get(); return d != nil && d.failure == "" && len(rows()) == 0 }, func() {
		ui.Text(func() string {
			if len(p.data.Get().tasks) == 0 {
				return "还没有定时任务。选择「新建任务」开始。"
			}
			return "没有符合筛选条件的任务。"
		})
	})
	ui.For(rows, taskKey, func(t *schedule.Task) {
		ui.ButtonBase().Label(func() string { return t.Name + " " + p.summary(t) }).Style(theme.NavRow, s.Width(s.Fill), s.Height(s.Auto), s.MinHeight(64), s.Padding(12)).OnClick(func() { p.selected.Set(t.ID); p.message.Set("") }).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() { heading(t.Name); ui.Text(t.Directory.Path); ui.Text(func() string { return p.summary(t) }) })
		})
	})
}
func taskKey(t *schedule.Task) *schedule.Task { return t }
func heading(text string)                     { ui.Text(text).Style(s.FontWeight(s.Semibold), s.FontSize(16)) }
func stamp(at time.Time) string               { return at.Local().Format("2006-01-02 15:04:05 MST") }
func period(plan schedule.Plan) string {
	switch plan.Frequency {
	case schedule.Hourly:
		return "每隔 1 小时"
	case schedule.Daily:
		return fmt.Sprintf("每天 %02d:%02d · %s", plan.Hour, plan.Minute, plan.TimeZone)
	default:
		return plan.Cron + " · " + plan.TimeZone
	}
}
func result(r sdk.RunRecord) string {
	switch r.Status {
	case sdk.RunStatusRunning:
		return "运行中"
	case sdk.RunStatusSucceeded:
		return "成功"
	default:
		if r.Error == schedule.ErrAborted.Error() {
			return "已中止"
		}
		return "失败 · " + r.Error
	}
}
func (p *Page) summary(t *schedule.Task) string {
	text := period(t.Plan)
	if t.Enabled {
		text += " · 已启用 · 下次 " + stamp(t.NextFireAt)
	} else {
		text += " · 已停用"
	}
	if len(t.History) > 0 {
		r := t.History[len(t.History)-1]
		text += " · 最近 " + stamp(r.StartedAt) + " " + result(r)
	}
	if t.Running && p.app.Sidebar.Statuses.Get()[t.ActiveSession].PendingApprovals > 0 {
		text += " · 等待审批"
	}
	return text
}

func (p *Page) detail() {
	components.ActionButton("返回列表", components.VariantGhost, func() { p.selected.Set(""); p.message.Set("") })
	current := func() []*schedule.Task {
		if d := p.data.Get(); d != nil {
			for _, t := range d.tasks {
				if t.ID == p.selected.Get() {
					return []*schedule.Task{t}
				}
			}
		}
		return nil
	}
	ui.Show(func() bool { return p.data.Get() != nil && p.data.Get().failure == "" && len(current()) == 0 }, func() { ui.Text("任务已删除。") })
	ui.For(current, taskKey, func(t *schedule.Task) {
		heading(t.Name)
		ui.Text(t.Directory.Path)
		ui.Text(t.Provider + " / " + t.Model)
		ui.Text(func() string { return p.summary(t) })
		ui.Text(t.Prompt)
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(8)).Children(func() {
			if t.Running {
				components.ActionButton("中止本轮", components.VariantDanger, func() { p.work(func() error { return p.jobs.AbortCurrent(*t) }, nil) }).Disabled(p.busy)
				if id := t.ActiveSession; id != "" {
					components.ActionButton("查看运行与审批", components.VariantPrimary, func() {
						p.Active.Set(false)
						if r, ok := p.app.Runner.(interface{ PendingRequests() []runner.ApprovalRef }); ok {
							for _, ref := range r.PendingRequests() {
								if ref.SessionID == id {
									p.app.Sidebar.OpenPendingApproval(id, ref.ApprovalID)
									return
								}
							}
						}
						p.app.Sidebar.OpenSession(id)
					})
				}
			} else {
				requested := ui.NewSignal(false)
				components.ActionButton("立即执行", components.VariantPrimary, func() {
					if requested.Peek() {
						return
					}
					requested.Set(true)
					p.message.Set("")
					go func() {
						err := p.jobs.RunCurrent(context.Background(), *t)
						p.ctx.Post(func() {
							requested.Set(false)
							if err != nil && err != schedule.ErrAborted {
								if p.selected.Peek() == t.ID {
									p.message.Set(err.Error())
								}
							}
						})
					}()
				}).Disabled(func() bool { return p.busy.Get() || requested.Get() })
				components.ActionButton("编辑", components.VariantSecondary, func() { p.edit(t) }).Disabled(p.busy)
				components.ActionButton("删除", components.VariantDanger, func() { p.deleting.Set(t) }).Disabled(p.busy)
			}
			label := "启用"
			if t.Enabled {
				label = "停用"
			}
			components.ActionButton(label, components.VariantSecondary, func() {
				if !t.Enabled {
					p.edit(t)
					p.draft.Peek().enabled.Set(true)
					return
				}
				p.work(func() error { return p.jobs.SetEnabled(t.ID, false) }, nil)
			}).Disabled(p.busy)
		})
		heading("执行历史 · 最近 20 次")
		if len(t.History) == 0 {
			ui.Text("尚无执行记录。")
		}
		for i := len(t.History) - 1; i >= 0; i-- {
			r := t.History[i]
			ui.Row().Style(s.Width(s.Fill), s.MinHeight(48), s.Wrap(true), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(stamp(r.StartedAt)+" · "+result(r)).Style(s.Grow(1), s.MinWidth(0))
				if r.SessionID != "" {
					if p.data.Peek().stored[r.SessionID] {
						components.ActionButton("打开会话", components.VariantSecondary, func() { p.Active.Set(false); p.app.Sidebar.OpenSession(r.SessionID) })
					} else {
						ui.Text("会话已删除或不可用")
					}
				}
			})
		}
	})
}
