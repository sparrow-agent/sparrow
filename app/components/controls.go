package components

import (
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
)

// ButtonVariant selects the semantic visual variant of ActionButton.
type ButtonVariant int

const (
	VariantPrimary ButtonVariant = iota
	VariantSecondary
	VariantGhost
	VariantDanger
)

// BadgeVariant selects the semantic color pair of StatusBadge.
type BadgeVariant int

const (
	BadgeNeutral BadgeVariant = iota
	BadgeWarning
	BadgeDanger
	BadgeSuccess
	BadgeInfo
)

// IconButton renders a 32×32 accessible icon-only button using theme.IconBtn.
func IconButton(icon *ui.SVG, label string, onClick func()) ui.Element {
	return ui.ButtonBase().
		Label(label).
		Tooltip(label).
		Style(theme.IconBtn).
		OnClick(onClick).
		Children(func() {
			ui.Icon(icon).Style(s.Width(16), s.Height(16))
		})
}

// IconButtonStateful renders a 32×32 icon-only button with reactive active/disabled state.
func IconButtonStateful(icon *ui.SVG, label string, active func() bool, disabled func() bool, onClick func()) ui.Element {
	el := ui.ButtonBase().
		Label(label).
		Tooltip(label).
		Style(s.Dynamic(func() s.Attr {
			if active != nil && active() {
				return theme.IconBtnActive
			}
			return theme.IconBtn
		})).
		OnClick(onClick).
		Children(func() {
			ui.Icon(icon).Style(s.Width(16), s.Height(16))
		})
	if disabled != nil {
		el.Disabled(disabled)
	}
	return el
}

// ActionButton renders a styled Sparrow button following DESIGN-SYSTEM.md §04.
func ActionButton(label string, variant ButtonVariant, onClick func()) ui.Element {
	var st s.Attr
	switch variant {
	case VariantPrimary:
		st = theme.BtnPrimary
	case VariantDanger:
		st = theme.BtnDanger
	case VariantGhost:
		st = theme.BtnGhost
	default:
		st = theme.BtnSecondary
	}
	return ui.ButtonBase().
		Label(label).
		Style(st).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.NoWrap(true))
		})
}

// StatusBadge renders a compact pill badge with explicit semantic color pairs.
func StatusBadge(text string, variant BadgeVariant) ui.Element {
	var bg, fg s.Color
	switch variant {
	case BadgeWarning:
		bg, fg = theme.Colors.StatusWarningBg, theme.Colors.StatusWarning
	case BadgeDanger:
		bg, fg = theme.Colors.StatusDangerBg, theme.Colors.StatusDanger
	case BadgeSuccess:
		bg, fg = theme.Colors.MessageUser, theme.Colors.StatusSuccess
	case BadgeInfo:
		bg, fg = theme.Colors.SurfaceGroup, theme.Colors.StatusInfo
	default:
		bg, fg = theme.Colors.SurfaceSelected, theme.Colors.TextSecondary
	}
	return ui.Row().
		Style(
			s.Padding(2, 7),
			s.Radius(theme.RadiusPill),
			s.Background(bg),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).
		Children(func() {
			ui.Text(text).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(fg), s.NoWrap(true), theme.TabularNums)
		})
}

// SectionDivider renders a 1pt subtle horizontal rule between layout sections.
func SectionDivider() ui.Element {
	return ui.Box().Style(s.Height(1), s.Width(s.Fill), s.Background(theme.Colors.BorderSubtle), s.NoShrink(true))
}

// CopyButton copies getText() to the system clipboard and flips its icon to a
// green checkmark inline for 1.5s, canceling safely on unmount.
func CopyButton(label string, getText func() string) ui.Element {
	c := ui.Current()
	copied := ui.NewSignal(false)
	var unmounted atomic.Bool
	var timerSeq atomic.Uint64
	ui.OnCleanup(func() {
		unmounted.Store(true)
	})

	return ui.ButtonBase().
		Label(label).
		Tooltip(func() string {
			if copied.Get() {
				return "已复制"
			}
			return label
		}).
		Style(theme.IconBtn).
		OnClick(func() {
			if getText == nil {
				return
			}
			text := getText()
			if text == "" {
				return
			}
			c.WriteClipboard(text)
			copied.Set(true)
			seq := timerSeq.Add(1)
			go func() {
				time.Sleep(1500 * time.Millisecond)
				if unmounted.Load() || timerSeq.Load() != seq {
					return
				}
				c.Post(func() {
					if unmounted.Load() || timerSeq.Load() != seq {
						return
					}
					copied.Set(false)
				})
			}()
		}).
		Children(func() {
			ui.Show(copied.Get, func() {
				ui.Icon(theme.IconCheck).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.StatusSuccess))
			}, func() {
				ui.Icon(theme.IconCopy).Style(s.Width(15), s.Height(15))
			})
		})
}
