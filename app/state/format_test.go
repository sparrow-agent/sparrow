package state

import (
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow/core/timeline"
)

func TestFormatTokenCount(t *testing.T) {
	cases := []struct {
		n    int
		want string
	}{
		{-5, "0"},
		{0, "0"},
		{512, "512"},
		{999, "999"},
		{1000, "1k"},
		{1500, "1.5k"},
		{9950, "10k"},
		{10000, "10k"},
		{54321, "54k"},
		{128000, "128k"},
		{1000000, "1M"},
		{1250000, "1.3M"},
		{1300000, "1.3M"},
	}
	for _, tc := range cases {
		if got := FormatTokenCount(tc.n); got != tc.want {
			t.Errorf("FormatTokenCount(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestFormatContextUsage(t *testing.T) {
	cases := []struct {
		name      string
		usage     timeline.UsageSnapshot
		wantText  string
		wantLevel UsageLevel
	}{
		{
			name:      "empty",
			usage:     timeline.UsageSnapshot{},
			wantText:  "Ctx —",
			wantLevel: UsageNormal,
		},
		{
			name:      "window zero with used",
			usage:     timeline.UsageSnapshot{ContextUsedTokens: 12000},
			wantText:  "Ctx 12k",
			wantLevel: UsageNormal,
		},
		{
			name: "normal",
			usage: timeline.UsageSnapshot{
				ContextUsedTokens:   54000,
				ContextWindowTokens: 128000,
				ContextUsageRatio:   0.42,
			},
			wantText:  "Ctx 42% (54k/128k)",
			wantLevel: UsageNormal,
		},
		{
			name: "warning at 80 percent",
			usage: timeline.UsageSnapshot{
				ContextUsedTokens:   80000,
				ContextWindowTokens: 100000,
			},
			wantText:  "Ctx 80% (80k/100k)",
			wantLevel: UsageWarning,
		},
		{
			name: "danger at 95 percent",
			usage: timeline.UsageSnapshot{
				ContextUsedTokens:   95000,
				ContextWindowTokens: 100000,
				ContextUsageRatio:   0.95,
			},
			wantText:  "Ctx 95% (95k/100k)",
			wantLevel: UsageDanger,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotText, gotLevel := FormatContextUsage(tc.usage)
			if gotText != tc.wantText || gotLevel != tc.wantLevel {
				t.Fatalf("got (%q, %v), want (%q, %v)", gotText, gotLevel, tc.wantText, tc.wantLevel)
			}
		})
	}
}

func TestFormatCacheHit(t *testing.T) {
	if got := FormatCacheHit(timeline.UsageSnapshot{HasCacheActivity: false, CacheHitRatio: 0.9}); got != "Cache —" {
		t.Fatalf("expected Cache —, got %q", got)
	}
	if got := FormatCacheHit(timeline.UsageSnapshot{HasCacheActivity: true, CacheHitRatio: 0.78}); got != "Cache 78%" {
		t.Fatalf("expected Cache 78%%, got %q", got)
	}
	if got := FormatCacheHit(timeline.UsageSnapshot{HasCacheActivity: true, CacheHitRatio: 1.5}); got != "Cache 100%" {
		t.Fatalf("expected Cache 100%%, got %q", got)
	}
	if got := FormatCacheHit(timeline.UsageSnapshot{HasCacheActivity: true, CacheHitRatio: -0.2}); got != "Cache 0%" {
		t.Fatalf("expected Cache 0%%, got %q", got)
	}
}

func TestFormatCostUSD(t *testing.T) {
	cases := []struct {
		cost float64
		want string
	}{
		{-1, "$0.00"},
		{0, "$0.00"},
		{0.0001, "<$0.001"},
		{0.00099, "<$0.001"},
		{0.001, "$0.001"},
		{0.042, "$0.042"},
		{1.2345, "$1.234"},
	}
	for _, tc := range cases {
		if got := FormatCostUSD(tc.cost); got != tc.want {
			t.Errorf("FormatCostUSD(%v) = %q, want %q", tc.cost, got, tc.want)
		}
	}
}

func TestFormatCompactToastAndHelpers(t *testing.T) {
	if got := FormatCompactToast(nil); got != "压缩完成" {
		t.Fatalf("nil compact toast = %q", got)
	}
	if got := FormatCompactToast(&agent.CompactionResult{TokensBefore: 120000, TokensAfter: 38000}); got != "压缩完成：120k → 38k tokens" {
		t.Fatalf("compact toast = %q", got)
	}
	if got := ShortModelName("anthropic/claude-sonnet-4"); got != "claude-sonnet-4" {
		t.Fatalf("ShortModelName = %q", got)
	}
	if got := ShortModelName("gpt-5"); got != "gpt-5" {
		t.Fatalf("ShortModelName = %q", got)
	}
	if got := FormatFileSize(512); got != "512 B" {
		t.Fatalf("FormatFileSize = %q", got)
	}
	if got := FormatFileSize(2048); got != "2.0 KB" {
		t.Fatalf("FormatFileSize = %q", got)
	}
	if got := FormatFileSize(3 << 20); got != "3.0 MB" {
		t.Fatalf("FormatFileSize = %q", got)
	}

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if got := FormatRelativeTime(now.Add(-20*time.Second), now); got != "刚刚" {
		t.Fatalf("got %q", got)
	}
	if got := FormatRelativeTime(now.Add(-5*time.Minute), now); got != "5 分钟前" {
		t.Fatalf("got %q", got)
	}
	if got := FormatRelativeTime(now.Add(-3*time.Hour), now); got != "3 小时前" {
		t.Fatalf("got %q", got)
	}
	if got := FormatRelativeTime(now.Add(-2*24*time.Hour), now); got != "2 天前" {
		t.Fatalf("got %q", got)
	}
	if got := FormatRelativeTime(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), now); got != "10-01" {
		t.Fatalf("got %q", got)
	}
	if got := FormatRelativeTime(time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC), now); got != "2025-10-01" {
		t.Fatalf("got %q", got)
	}
}
