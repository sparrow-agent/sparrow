package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

type noticeVariant struct {
	kind  timeline.NoticeKind
	level timeline.NoticeLevel
}

// NoticeBanner renders compaction, branch summary, conflict, abort, error, and
// informational timeline notice rows.
func NoticeBanner(row *state.TimelineRow, onReload func(), onToggle ...func(*state.TimelineRow)) {
	var toggleFn func(*state.TimelineRow)
	if len(onToggle) > 0 {
		toggleFn = onToggle[0]
	}
	ui.DynamicOn(func() noticeVariant {
		n := row.Notice.Get()
		return noticeVariant{kind: n.Kind, level: n.Level}
	}, func(v noticeVariant) {
		switch v.kind {
		case timeline.NoticeBranchSummary:
			ui.Column().Style(theme.NoticeCard).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Text(func() string {
						if t := row.Notice.Get().Title; t != "" {
							return t + "（已切换分支）"
						}
						return "分支切换摘要"
					}).Style(theme.TypeMeta)
					ui.ButtonBase().
						Label(func() string {
							if row.Expanded.Get() {
								return "收起"
							}
							return "展开"
						}).
						Style(theme.BtnGhost, s.MinHeight(26), s.Padding(0, 8)).
						OnClick(func() {
							if toggleFn != nil {
								toggleFn(row)
								return
							}
							row.Expanded.Set(!row.Expanded.Peek())
						}).
						Children(func() {
							ui.Text(func() string {
								if row.Expanded.Get() {
									return "收起"
								}
								return "展开"
							}).Style(s.FontSize(12), s.FontWeight(s.Medium))
						})
				})
				ui.Show(row.Expanded.Get, func() {
					ui.Text(func() string { return row.Notice.Get().Body }).
						Selectable().
						Style(theme.Body)
				})
			})

		case timeline.NoticeCompaction:
			ui.Row().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingMaxWidth), s.Align(s.Center), s.Gap(10), s.Padding(6, 0)).Children(func() {
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(theme.Colors.BorderSubtle))
				ui.Text(func() string {
					n := row.Notice.Get()
					if n.Body != "" {
						return n.Title + " · " + n.Body
					}
					return n.Title
				}).Style(theme.TypeCaption)
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(theme.Colors.BorderSubtle))
			})

		case timeline.NoticeConflict:
			ui.Row().Style(theme.BannerWarning, s.MaxWidth(theme.ReadingMaxWidth), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Icon(theme.IconAlertCircle).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.StatusWarning), s.NoShrink(true))
					ui.Text(func() string {
						n := row.Notice.Get()
						if n.Body != "" {
							return n.Title + "：" + n.Body
						}
						return n.Title
					}).Selectable().Style(s.FontSize(13), s.TextColor(theme.Colors.StatusWarning), s.Grow(1), s.MinWidth(0))
				})
				ActionButton("重新加载", VariantSecondary, func() {
					if onReload != nil {
						onReload()
					}
				})
			})

		case timeline.NoticeErrorKind:
			ui.Column().Style(theme.BannerError, s.MaxWidth(theme.ReadingMaxWidth)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Icon(theme.IconAlertCircle).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.StatusDanger), s.NoShrink(true))
					ui.Show(func() bool { return row.Notice.Get().Title != "" }, func() {
						ui.Text(func() string { return row.Notice.Get().Title }).
							Style(theme.Subtitle, s.TextColor(theme.Colors.StatusDanger))
					})
				})
				ui.Show(func() bool { return row.Notice.Get().Body != "" }, func() {
					ui.Text(func() string { return row.Notice.Get().Body }).
						Selectable().
						Style(s.FontSize(13), s.TextColor(theme.Colors.StatusDanger))
				})
			})

		case timeline.NoticeAbort:
			ui.Row().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingMaxWidth), s.Align(s.Center), s.Gap(10), s.Padding(6, 0)).Children(func() {
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(theme.Colors.BorderSubtle))
				ui.Text(func() string {
					if t := row.Notice.Get().Title; t != "" {
						return t
					}
					return "已中止本次生成"
				}).Style(theme.TypeCaption)
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(theme.Colors.BorderSubtle))
			})

		default:
			st := theme.NoticeCard
			switch v.level {
			case timeline.NoticeWarning:
				st = s.Of(theme.BannerWarning, s.MaxWidth(theme.ReadingMaxWidth))
			case timeline.NoticeError:
				st = s.Of(theme.BannerError, s.MaxWidth(theme.ReadingMaxWidth))
			}
			ui.Column().Style(st).Children(func() {
				ui.Show(func() bool { return row.Notice.Get().Title != "" }, func() {
					ui.Text(func() string { return row.Notice.Get().Title }).Style(theme.Body)
				})
				ui.Show(func() bool { return row.Notice.Get().Body != "" }, func() {
					ui.Text(func() string { return row.Notice.Get().Body }).Selectable().Style(theme.TypeMeta)
				})
			})
		}
	})
}

// ConflictBanner renders the sticky external-modification warning bar above
// the composer while preserving the user's draft.
func ConflictBanner(msg *ui.Signal[string], onReload func()) {
	ui.Row().Style(theme.BannerWarning, s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Icon(theme.IconAlertCircle).Style(s.Width(16), s.Height(16), s.TextColor(theme.Colors.StatusWarning), s.NoShrink(true))
			ui.Text(msg).Selectable().Style(s.FontSize(13), s.TextColor(theme.Colors.StatusWarning), s.Grow(1), s.MinWidth(0))
		})
		ActionButton("重新加载", VariantSecondary, func() {
			if onReload != nil {
				onReload()
			}
		})
	})
}
