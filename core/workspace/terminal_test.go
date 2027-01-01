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
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []TerminalTarget{{"", dir, true, info}, {"s", dir, false, info}, {"s", "", true, info}, {"s", ".", true, info}, {"s", file, true, info}, {"s", filepath.Join(dir, "missing"), true, info}} {
		if _, err := target.Open(); err == nil {
			t.Errorf("accepted %+v", target)
		}
	}
}

func TestTerminalReservations(t *testing.T) {
	id := t.TempDir()
	first, err := AdmitTerminal(id)
	if err != nil {
		t.Fatal(err)
	}
	second, err := AdmitTerminal(id)
	if err != nil {
		t.Fatal(err)
	}
	first()
	if _, err = ReserveSessionDeletion(id); err == nil {
		t.Fatal("second tab ignored")
	}
	second()
	finish, err := ReserveSessionDeletion(id)
	if err != nil {
		t.Fatal(err)
	}
	finish(true)
	if _, err = AdmitTerminal(id); err == nil {
		t.Fatal("stale snapshot after success")
	}
	leave, err := ReserveRemoval()
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	if _, err = AdmitTerminal("other"); err == nil {
		t.Fatal("started during removal")
	}
}
