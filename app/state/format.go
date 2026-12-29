package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

// ToolOutputTruncateBytes is the default preview cap for tool output blocks.
const ToolOutputTruncateBytes = 8 * 1024

const maxSummaryRunes = 80

// FormatJSONArgs pretty-prints valid JSON with two-space indentation.
// When raw is empty or whitespace it returns "". Invalid JSON is returned trimmed.
func FormatJSONArgs(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, trimmed, "", "  "); err != nil {
		return string(trimmed)
	}
	return buf.String()
}

// ExtractToolSummary produces a concise single-line summary for a tool call.
func ExtractToolSummary(toolName string, raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err == nil {
		switch strings.ToLower(toolName) {
		case "bash":
			if cmd := firstStringField(obj, "command"); cmd != "" {
				return truncateRunes(firstNonEmptyLine(cmd), maxSummaryRunes)
			}
		case "read", "write", "edit":
			if p := firstStringField(obj, "path", "file_path"); p != "" {
				return truncateRunes(firstNonEmptyLine(p), maxSummaryRunes)
			}
		case "grep", "find":
			if pat := firstStringField(obj, "pattern", "query"); pat != "" {
				return truncateRunes(firstNonEmptyLine(pat), maxSummaryRunes)
			}
		}
	}

	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err == nil {
		return truncateRunes(compact.String(), maxSummaryRunes)
	}
	return truncateRunes(firstNonEmptyLine(string(trimmed)), maxSummaryRunes)
}

func firstStringField(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return strings.TrimSpace(s)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "…"
}

// TruncateOutput caps output at maxBytes on a valid UTF-8 rune boundary.
func TruncateOutput(output string, maxBytes int) (preview string, truncated bool, totalKiB float64) {
	totalKiB = float64(len(output)) / 1024.0
	if maxBytes <= 0 || len(output) <= maxBytes {
		return output, false, totalKiB
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(output[cut]) {
		cut--
	}
	return output[:cut], true, totalKiB
}

// FormatDuration formats tool execution duration compactly.
func FormatDuration(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	mins := int(d / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%ds", mins, secs)
}

// FormatThinkingDuration formats thinking duration in whole seconds when >= 1s.
func FormatThinkingDuration(d time.Duration) string {
	if d < time.Second {
		return ""
	}
	secs := int(d.Round(time.Second).Seconds())
	return fmt.Sprintf("%ds", secs)
}

// ShortenPath replaces the current user's home directory prefix with "~".
func ShortenPath(cwd string) string {
	if cwd == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return cwd
	}
	cleanCwd := filepath.Clean(cwd)
	cleanHome := filepath.Clean(home)
	if cleanCwd == cleanHome {
		return "~"
	}
	if strings.HasPrefix(cleanCwd, cleanHome+string(os.PathSeparator)) {
		return "~" + cleanCwd[len(cleanHome):]
	}
	return cwd
}

// UsageLevel classifies context window pressure for status bar coloring.
type UsageLevel int

const (
	UsageNormal UsageLevel = iota
	UsageWarning
	UsageDanger
)

// FormatTokenCount formats a token count compactly (e.g. 512, 1.5k, 54k, 1.2M).
func FormatTokenCount(n int) string {
	if n < 0 {
		n = 0
	}
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	if n < 10_000 {
		tenths := math.Round(float64(n) / 100.0)
		if tenths >= 100 {
			return "10k"
		}
		return strings.TrimSuffix(fmt.Sprintf("%.1f", tenths/10.0), ".0") + "k"
	}
	if n < 1_000_000 {
		k := int(math.Round(float64(n) / 1000.0))
		if k >= 1000 {
			return "1M"
		}
		return fmt.Sprintf("%dk", k)
	}
	v := math.Round(float64(n)/100_000.0) / 10.0
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + "M"
}

// FormatContextUsage formats context window usage and returns its alert level.
func FormatContextUsage(u timeline.UsageSnapshot) (string, UsageLevel) {
	if u.ContextWindowTokens > 0 {
		ratio := u.ContextUsageRatio
		if ratio == 0 && u.ContextUsedTokens > 0 {
			ratio = float64(u.ContextUsedTokens) / float64(u.ContextWindowTokens)
		}
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
		pct := int(math.Round(ratio * 100))
		text := fmt.Sprintf("Ctx %d%% (%s/%s)", pct, FormatTokenCount(u.ContextUsedTokens), FormatTokenCount(u.ContextWindowTokens))
		switch {
		case ratio >= 0.95:
			return text, UsageDanger
		case ratio >= 0.80:
			return text, UsageWarning
		default:
			return text, UsageNormal
		}
	}
	if u.ContextUsedTokens > 0 {
		return fmt.Sprintf("Ctx %s", FormatTokenCount(u.ContextUsedTokens)), UsageNormal
	}
	return "Ctx —", UsageNormal
}

// FormatCacheHit formats the prompt cache hit ratio.
func FormatCacheHit(u timeline.UsageSnapshot) string {
	if !u.HasCacheActivity {
		return "Cache —"
	}
	ratio := u.CacheHitRatio
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	return fmt.Sprintf("Cache %d%%", int(math.Round(ratio*100)))
}

// FormatCostUSD formats cumulative session cost in USD.
func FormatCostUSD(cost float64) string {
	if cost <= 0 {
		return "$0.00"
	}
	if cost < 0.001 {
		return "<$0.001"
	}
	return fmt.Sprintf("$%.3f", cost)
}

// FormatCostDisplay returns a formatted USD cost when positive, or "" when
// unknown/unpriced so UI chrome does not mislabel missing pricing as $0.00.
func FormatCostDisplay(cost float64) string {
	if cost <= 0 {
		return ""
	}
	return FormatCostUSD(cost)
}

// FormatContextCompact formats context window utilization concisely for the
// redesigned composer footer ("上下文 24%", "上下文 54k", or "上下文 暂无统计").
func FormatContextCompact(u timeline.UsageSnapshot) (string, UsageLevel) {
	if u.ContextWindowTokens > 0 {
		ratio := u.ContextUsageRatio
		if ratio == 0 && u.ContextUsedTokens > 0 {
			ratio = float64(u.ContextUsedTokens) / float64(u.ContextWindowTokens)
		}
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
		pct := int(math.Round(ratio * 100))
		text := fmt.Sprintf("上下文 %d%%", pct)
		switch {
		case ratio >= 0.95:
			return text, UsageDanger
		case ratio >= 0.80:
			return text, UsageWarning
		default:
			return text, UsageNormal
		}
	}
	if u.ContextUsedTokens > 0 {
		return fmt.Sprintf("上下文 %s", FormatTokenCount(u.ContextUsedTokens)), UsageNormal
	}
	return "上下文 —", UsageNormal
}

// FormatCompactToast formats the completion toast message for manual compaction.
func FormatCompactToast(res *agent.CompactionResult) string {
	if res == nil {
		return "压缩完成"
	}
	return fmt.Sprintf("压缩完成：%s → %s tokens", FormatTokenCount(res.TokensBefore), FormatTokenCount(res.TokensAfter))
}

// FormatRelativeTime formats a session timestamp relative to now.
func FormatRelativeTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d/time.Hour))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d 天前", int(d/(24*time.Hour)))
	case t.Year() == now.Year():
		return t.Format("01-02")
	default:
		return t.Format("2006-01-02")
	}
}

// ShortModelName returns the trailing model segment after the last slash.
func ShortModelName(model string) string {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return ""
	}
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 && idx+1 < len(trimmed) {
		return trimmed[idx+1:]
	}
	return trimmed
}

// FormatFileSize formats a byte count compactly for attachment previews.
func FormatFileSize(n int) string {
	if n < 0 {
		n = 0
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024.0*1024.0))
}
