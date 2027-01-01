package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTerminalDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []TerminalTarget{{"", dir, true}, {"s", dir, false}, {"s", "", true}, {"s", ".", true}, {"s", file, true}, {"s", filepath.Join(dir, "missing"), true}} {
		if _, err := target.Directory(); err == nil {
			t.Errorf("accepted %+v", target)
		}
	}
}
