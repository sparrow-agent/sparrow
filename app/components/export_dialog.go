package components

import (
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
// then prompts for a destination path using saveFile off the UI thread.
func ExportDialog(open *ui.Signal[bool], chat *state.ChatState, saveFile func(mygo.SaveDialogOptions) (string, error)) {
	c := ui.Current()
	format := ui.NewSignal(string(session.FormatMarkdown))
	currentBranchOnly := ui.NewSignal(true)
	redact := ui.NewSignal(true)
	includeSystem := ui.NewSignal(false)

	var saving atomic.Bool
	var unmounted atomic.Bool
	ui.OnCleanup(func() {
		unmounted.Store(true)
	})

	startExport := func() {
		if saveFile == nil || !saving.CompareAndSwap(false, true) {
			return
		}
		target, ok := chat.CaptureExportTarget()
		if !ok {
			saving.Store(false)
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
				c.Toast("当前分支尚无已落盘节点，请等待本轮完成后再导出")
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
					c.Toast("选择导出路径失败：" + err.Error())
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
		panel.Style(s.Width(440), s.MaxWidth(520), s.Gap(12))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("导出会话").Style(theme.Title)
			ui.Button("关闭").OnClick(func() {
				open.Set(false)
			})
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

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(func() {
				open.Set(false)
			})
			ui.PrimaryButton("选择路径并导出").
				Disabled(func() bool { return saveFile == nil || len(chat.Items.Get()) == 0 }).
				OnClick(startExport)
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
