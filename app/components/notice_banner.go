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
					}).Style(theme.Muted)
					ui.Button(func() string {
						if row.Expanded.Get() {
							return "收起"
						}
						return "展开"
					}).OnClick(func() {
						if toggleFn != nil {
							toggleFn(row)
							return
						}
						row.Expanded.Set(!row.Expanded.Peek())
					})
				})
				ui.Show(row.Expanded.Get, func() {
					ui.Text(func() string { return row.Notice.Get().Body }).
						Selectable().
						Style(theme.Body)
				})
			})

		case timeline.NoticeCompaction:
			ui.Row().Style(s.Width(s.Fill), s.MaxWidth(820), s.Align(s.Center), s.Gap(8), s.Padding(4, 0)).Children(func() {
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(s.Palette.Border))
				ui.Text(func() string {
					n := row.Notice.Get()
					if n.Body != "" {
						return n.Title + " · " + n.Body
					}
					return n.Title
				}).Style(theme.Muted)
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(s.Palette.Border))
			})

		case timeline.NoticeConflict:
			ui.Row().Style(theme.BannerWarning, s.MaxWidth(820), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Text(func() string {
					n := row.Notice.Get()
					if n.Body != "" {
						return n.Title + "：" + n.Body
					}
					return n.Title
				}).Selectable().Style(theme.Body, s.Grow(1))
				ui.Button("重新加载").OnClick(func() {
					if onReload != nil {
						onReload()
					}
				})
			})

		case timeline.NoticeErrorKind:
			ui.Column().Style(theme.BannerError, s.MaxWidth(820)).Children(func() {
				ui.Show(func() bool { return row.Notice.Get().Title != "" }, func() {
					ui.Text(func() string { return row.Notice.Get().Title }).
						Style(theme.Subtitle, s.TextColor(s.Palette.Danger))
				})
				ui.Show(func() bool { return row.Notice.Get().Body != "" }, func() {
					ui.Text(func() string { return row.Notice.Get().Body }).
						Selectable().
						Style(theme.Body)
				})
			})

		case timeline.NoticeAbort:
			ui.Row().Style(s.Width(s.Fill), s.MaxWidth(820), s.Align(s.Center), s.Gap(8), s.Padding(4, 0)).Children(func() {
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(s.Palette.Border))
				ui.Text(func() string {
					if t := row.Notice.Get().Title; t != "" {
						return t
					}
					return "已中止本次生成"
				}).Style(theme.Muted)
				ui.Box().Style(s.Height(1), s.Grow(1), s.Background(s.Palette.Border))
			})

		default:
			st := theme.NoticeCard
			switch v.level {
			case timeline.NoticeWarning:
				st = s.Of(theme.BannerWarning, s.MaxWidth(820))
			case timeline.NoticeError:
				st = s.Of(theme.BannerError, s.MaxWidth(820))
			}
			ui.Column().Style(st).Children(func() {
				ui.Show(func() bool { return row.Notice.Get().Title != "" }, func() {
					ui.Text(func() string { return row.Notice.Get().Title }).Style(theme.Body)
				})
				ui.Show(func() bool { return row.Notice.Get().Body != "" }, func() {
					ui.Text(func() string { return row.Notice.Get().Body }).Selectable().Style(theme.Muted)
				})
			})
		}
	})
}

// ConflictBanner renders the sticky top external-modification warning bar.
func ConflictBanner(msg *ui.Signal[string], onReload func()) {
	ui.Row().Style(theme.BannerWarning, s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
		ui.Text(msg).Selectable().Style(theme.Body, s.Grow(1))
		ui.Button("重新加载").OnClick(func() {
			if onReload != nil {
				onReload()
			}
		})
	})
}
