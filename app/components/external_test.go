package components

import "testing"

func TestBlockLink(t *testing.T) {
	for _, raw := range []string{"http://", "https:relative", "https:///tmp", "file:///etc", "javascript:x", "mailto:", "mailto:a@b.com?subject=%0D%0A", "http://x@host", "//host"} {
		if !BlockLink(raw) {
			t.Errorf("allowed %q", raw)
		}
	}
	for _, raw := range []string{"https://example.com/a%20b", "mailto:a@example.com", "http://localhost:8080"} {
		if BlockLink(raw) {
			t.Errorf("blocked %q", raw)
		}
	}
}
