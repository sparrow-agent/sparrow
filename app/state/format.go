package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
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
