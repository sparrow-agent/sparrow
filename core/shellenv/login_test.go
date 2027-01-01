package shellenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoginCommandInvalid(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "shell")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"relative", dir, file, filepath.Join(dir, "missing")} {
		t.Setenv("SHELL", path)
		if _, err := LoginCommand(); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
}
