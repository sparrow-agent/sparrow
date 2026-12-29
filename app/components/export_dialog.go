package components

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow/app/state"
	"github.com/sparrow-agent/sparrow/app/theme"
)

var exportFormats = []string{
	string(session.FormatMarkdown),
	string(session.FormatJSON),
	string(session.FormatHTML),
}

func exportFormatLabel(v string) string {
	switch session.ExportFormat(v) {
	case session.FormatMarkdown:
		return "Markdown (.md)"
	case session.FormatJSON:
		return "JSON (.json)"
	case session.FormatHTML:
		return "HTML (.html)"
	default:
		return v
	}
}

func exportFormatExt(v string) (string, string) {
	switch session.ExportFormat(v) {
	case session.FormatJSON:
		return "JSON", "json"
	case session.FormatHTML:
		return "HTML", "html"
	default:
		return "Markdown", "md"
	}
}

// ExportDialog configures session export format, branch scope, and redaction,
// resetting to safe defaults on each open, surfacing risk warnings and inline
// errors, and capturing an immutable ExportTarget before opening the async
// native Save dialog.
func ExportDialog(open *ui.Signal[bool], chat *state.ChatState, saveFile func(mygo.SaveDialogOptions) (string, error)) {
	c := ui.Current()
	format := ui.NewSignal(string(session.FormatMarkdown))
	currentBranchOnly := ui.NewSignal(true)
	redact := ui.NewSignal(true)
	includeSystem := ui.NewSignal(false)
	panelError := ui.NewSignal("")

	// Always reset to safest defaults each time the dialog opens.
	ui.Watch(open.Get, func(on, prev bool) {
		if on && !prev {
			currentBranchOnly.Set(true)
			redact.Set(true)
			includeSystem.Set(false)
			panelError.Set("")
		}
	})

	var saving atomic.Bool
	var unmounted atomic.Bool
	ui.OnCleanup(func() {
		unmounted.Store(true)
	})

	startExport := func() {
		if saveFile == nil || !saving.CompareAndSwap(false, true) {
			return
		}
		panelError.Set("")
		target, ok := chat.CaptureExportTarget()
		if !ok {
			saving.Store(false)
			panelError.Set("当前没有可导出的活跃会话。")
			return
		}
		fmtStr := format.Peek()
		filterName, ext := exportFormatExt(fmtStr)
		title := strings.TrimSpace(target.Title)
		if title == "" {
			title = "sparrow-session"
		}
		defaultName := sanitizeFileStem(title) + "." + ext
		opts := session.ExportOptions{
			Format:              session.ExportFormat(fmtStr),
			Redact:              redact.Peek(),
			IncludeSystemPrompt: includeSystem.Peek(),
		}
		if currentBranchOnly.Peek() {
			if strings.TrimSpace(target.LeafID) == "" {
				saving.Store(false)
				panelError.Set("当前分支尚无已落盘节点，请等待本轮完成后再导出，或取消勾选“仅导出当前活跃分支”。")
				return
			}
			opts.LeafID = target.LeafID
		}

		go func() {
			defer saving.Store(false)
			outPath, err := saveFile(mygo.SaveDialogOptions{
				Title:             "导出会话",
				DefaultPath:       defaultName,
				CreateDirectories: true,
				Filters: []mygo.FileFilter{
					{Name: filterName, Extensions: []string{ext}},
				},
			})
			if unmounted.Load() {
				return
			}
			c.Post(func() {
				if unmounted.Load() {
					return
				}
				if err != nil {
					panelError.Set("选择导出路径失败：" + err.Error())
					return
				}
				if strings.TrimSpace(outPath) == "" {
					return
				}
				open.Set(false)
				chat.ExportToTarget(target, outPath, opts)
			})
		}()
	}

	ui.Dialog(open, func(panel ui.Element) {
		panel.Style(s.Width(480), s.MaxWidth(s.Percent(92)), s.Padding(22), s.Gap(14))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("导出会话").Style(theme.TypeTitle)
			IconButton(theme.IconClose, "关闭", func() {
				open.Set(false)
			})
		})

		// Target session & branch summary box
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Gap(4),
			s.Radius(theme.RadiusList),
			s.Background(theme.Colors.SurfaceGroup),
			s.BorderWidth(1),
			s.BorderColor(theme.Colors.BorderSubtle),
		).Children(func() {
			ui.Text(func() string {
				if t := strings.TrimSpace(chat.Title.Get()); t != "" {
					return t
				}
				return "新会话"
			}).Style(theme.TypeLabel, s.SingleLine(true))
			ui.Text(func() string {
				leaf := strings.TrimSpace(chat.CurrentLeafID.Get())
				branches := chat.Tree.Get().LeafCount
				if branches < 1 {
					branches = 1
				}
				if leaf == "" {
					return fmt.Sprintf("尚无已落盘节点 · 共 %d 条分支", branches)
				}
				shortLeaf := leaf
				if len(shortLeaf) > 10 {
					shortLeaf = shortLeaf[:10]
				}
				return fmt.Sprintf("当前节点：%s · 共 %d 条分支", shortLeaf, branches)
			}).Style(theme.TypeCaption)
		})

		ui.Form(func() {
			ui.Field("导出格式", func() {
				ui.SelectNamed(format, exportFormats, exportFormatLabel).Label("导出格式")
			})
		})

		ui.Column().Style(s.Gap(8)).Children(func() {
			ui.Checkbox(currentBranchOnly, "仅导出当前活跃分支")
			ui.Checkbox(redact, "脱敏敏感信息（推荐）")
			ui.Checkbox(includeSystem, "包含 System Prompt")
		})

		// Risk warning banner when scope is widened or sensitive content exposed
		ui.Show(func() bool {
			return !currentBranchOnly.Get() || !redact.Get() || includeSystem.Get()
		}, func() {
			ui.Column().Style(theme.BannerWarning, s.Gap(4)).Children(func() {
				ui.Show(func() bool { return !currentBranchOnly.Get() }, func() {
					ui.Text("• 将导出全部历史分支，可能包含已放弃的探索内容。").Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusWarning))
				})
				ui.Show(func() bool { return !redact.Get() }, func() {
					ui.Text("• 已关闭脱敏，导出文件可能暴露密钥、Token 或敏感路径。").Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusWarning))
				})
				ui.Show(func() bool { return includeSystem.Get() }, func() {
					ui.Text("• 导出文件将包含完整的系统提示词。").Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusWarning))
				})
			})
		})

		// Inline panel error above action buttons
		ui.Show(func() bool { return panelError.Get() != "" }, func() {
			ui.Row().Style(theme.BannerError, s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Icon(theme.IconAlertCircle).Style(s.Width(15), s.Height(15), s.TextColor(theme.Colors.StatusDanger), s.NoShrink(true))
				ui.Text(panelError).Style(s.FontSize(12.5), s.TextColor(theme.Colors.StatusDanger), s.Grow(1), s.MinWidth(0))
			})
		})

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			ActionButton("取消", VariantSecondary, func() {
				open.Set(false)
			})
			ui.ButtonBase().
				Label("选择路径并导出").
				Style(theme.BtnPrimary).
				Disabled(func() bool { return saveFile == nil || len(chat.Items.Get()) == 0 }).
				OnClick(startExport).
				Children(func() {
					ui.Text("选择路径并导出").Style(s.NoWrap(true))
				})
		})
	})
}

func sanitizeFileStem(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('-')
		default:
			if r >= 0x20 {
				b.WriteRune(r)
			}
		}
	}
	res := strings.TrimSpace(b.String())
	if res == "" {
		return "sparrow-session"
	}
	runes := []rune(res)
	if len(runes) > 48 {
		return string(runes[:48])
	}
	return res
}
