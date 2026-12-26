package settings

import (
	"sync/atomic"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

func decisionToKey(d trust.Decision) string {
	switch d {
	case trust.Trusted:
		return "trusted"
	case trust.Untrusted:
		return "untrusted"
	default:
		return "undecided"
	}
}

func keyToDecision(k string) trust.Decision {
	switch k {
	case "trusted":
		return trust.Trusted
	case "untrusted":
		return trust.Untrusted
	default:
		return trust.Undecided
	}
}

func decisionLabel(k string) string {
	switch k {
	case "trusted":
		return "信任"
	case "untrusted":
		return "不信任"
	default:
		return "未决定"
	}
}

func renderTrustTab(st *state.SettingsState, opts Options) {
	c := ui.Current()
	var picking atomic.Bool
	var unmounted atomic.Bool
	ui.OnCleanup(func() {
		unmounted.Store(true)
	})

	pickAndAdd := func() {
		if opts.PickDirectory == nil || !picking.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer picking.Store(false)
			dir, err := opts.PickDirectory("选择要信任的项目目录")
			if unmounted.Load() {
				return
			}
			c.Post(func() {
				if unmounted.Load() {
					return
				}
				if err != nil {
					st.ErrorMsg.Set("选择目录失败：" + err.Error())
					return
				}
				if dir == "" {
					return
				}
				st.SetDirectoryTrust(dir, trust.Trusted)
			})
		}()
	}

	cols := []ui.TableColumn{
		{Title: "目录路径", MinWidth: 260},
		{Title: "信任策略", Width: 150},
		{Title: "操作", Width: 90, Fixed: true},
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(12), s.Padding(4, 0)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("已记录的目录信任策略").Style(theme.Subtitle)
			ui.PrimaryButton("+ 添加目录").OnClick(pickAndAdd)
		})

		ui.Show(func() bool { return len(st.TrustedDirs.Get()) == 0 }, func() {
			ui.Text("暂无已配置的目录信任记录。").Style(theme.Muted)
		})

		ui.Table(st.TrustedDirs.Get, func(e trust.Entry) string {
			return e.Path
		}, cols, func(e trust.Entry, col int) {
			path := e.Path
			switch col {
			case 0:
				ui.Text(path).Style(theme.Mono, s.SingleLine(true))
			case 1:
				decKey := ui.NewSignal(decisionToKey(e.Decision))
				ui.Watch(func() string {
					for _, cur := range st.TrustedDirs.Get() {
						if cur.Path == path {
							return decisionToKey(cur.Decision)
						}
					}
					return decisionToKey(e.Decision)
				}, func(want, _ string) {
					if decKey.Peek() != want {
						decKey.Set(want)
					}
				})
				ui.SelectNamed(decKey, []string{"trusted", "untrusted", "undecided"}, decisionLabel).
					Label("信任策略 " + path).
					Disabled(func() bool { return st.TrustPending.Get()[path] }).
					OnChange(func() {
						st.SetDirectoryTrust(path, keyToDecision(decKey.Peek()))
					})
			case 2:
				ui.Button("移除").
					Style(s.TextColor(s.Palette.Danger)).
					Disabled(func() bool { return st.TrustPending.Get()[path] }).
					OnClick(func() {
						st.ForgetDirectoryTrust(path)
					})
			}
		}).Label("目录信任列表").Style(s.Grow(1), s.MinHeight(200), s.Width(s.Fill))

		ui.Text("标记为“信任”的目录在工具审批时允许免确认执行受控工具，且允许扫描该项目下的 .sparrow/skills 与 .sparrow/prompts。").
			Style(theme.Muted)
	})
}
