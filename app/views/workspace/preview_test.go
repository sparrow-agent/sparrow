package workspace

import "testing"

func TestLocation(t *testing.T) {
	for _, tc := range []struct {
		raw, p string
		line   int
	}{{"a b/中文.go:606", "a b/中文.go", 606}, {"file", "file", 0}, {"file:0", "file", -1}, {"file:-1", "file", -1}, {"file:bad", "file", -1}} {
		if p, n := parseLocation(tc.raw); p != tc.p || n != tc.line {
			t.Errorf("%s: %s %d", tc.raw, p, n)
		}
	}
}
