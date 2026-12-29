package settings

import (
	"sync/atomic"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/app/components"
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

	// Separate directory picking from granting trust: confirm path and policy first.
	pendingAddDir := ui.NewSignal("")
	pendingAddPolicy := ui.NewSignal("trusted")
	addConfirmOpen := ui.NewSignal(false)
	ui.Watch(pendingAddDir.Get, func(d, _ string) {
		addConfirmOpen.Set(d != "")
	})

	ui.Dialog(addConfirmOpen, func(panel ui.Element) {
		panel.Style(s.Width(480), s.MaxWidth(s.Percent(92)), s.Padding(22), s.Gap(14))
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(theme.IconShield).Style(s.Width(18), s.Height(18), s.TextColor(theme.Colors.StatusWarning))
			ui.Text("配置目录信任策略").Style(theme.TypeTitle)
		})
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Radius(theme.RadiusList),
			s.Background(theme.Colors.SurfaceGroup),
			s.BorderWidth(1),
			s.BorderColor(theme.Colors.BorderSubtle),
		).Children(func() {
			ui.Text(pendingAddDir).Selectable().Style(theme.TypeMonoSmall, s.BreakAll(true))
		})
		ui.Form(func() {
			ui.Field("信任策略", func() {
				ui.SelectNamed(pendingAddPolicy, []string{"trusted", "untrusted", "undecided"}, decisionLabel).Label("新增目录信任策略")
			})
		})
		ui.Text("标记为“信任”后，该目录内的受控工具可能免确认执行，且允许扫描项目级技能与提示模板。").Style(theme.TypeMeta)
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			components.ActionButton("取消", components.VariantSecondary, func() {
				pendingAddDir.Set("")
			})
			components.ActionButton("确认保存策略", components.VariantPrimary, func() {
				dir := pendingAddDir.Peek()
				dec := keyToDecision(pendingAddPolicy.Peek())
				pendingAddDir.Set("")
				if dir != "" {
					st.SetDirectoryTrust(dir, dec)
				}
			})
		})
	})

	pickAndAdd := func() {
		if opts.PickDirectory == nil || !picking.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer picking.Store(false)
			dir, err := opts.PickDirectory("选择要配置信任策略的项目目录")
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
				pendingAddPolicy.Set("trusted")
				pendingAddDir.Set(dir)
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

		// Post-revocation session-instance lifetime recovery banner (UX-SPEC §4)
		ui.Show(func() bool { return st.TrustRevokedNotice.Get() != "" }, func() {
			ui.Row().Style(theme.BannerWarning, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Icon(theme.IconAlertCircle).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.StatusWarning), s.NoShrink(true))
					ui.Text(st.TrustRevokedNotice).Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusWarning), s.Grow(1), s.MinWidth(0))
				})
				components.IconButton(theme.IconClose, "关闭提示", func() {
					st.TrustRevokedNotice.Set("")
				})
			})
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
					Style(s.TextColor(theme.Colors.StatusDanger)).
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
