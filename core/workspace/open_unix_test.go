//go:build unix

package workspace

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFIFOAndReplacement(t *testing.T) {
	d := t.TempDir()
	r := setup(t, d)
	p := filepath.Join(d, "target")
	if err := unix.Mkfifo(p, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, e := r.ReadPreview(t.Context(), "target"); done <- e }()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("accepted FIFO")
		}
	case <-time.After(time.Second):
		t.Fatal("blocked on FIFO")
	}
	put(t, d, "safe", "ok")
	put(t, d, ".git/config", "secret")
	finished := make(chan error, 1)
	go func() {
		for i := range 100 {
			dest := "safe"
			if i%2 == 0 {
				dest = ".git/config"
			}
			if err := os.Symlink(dest, p+".tmp"); err != nil {
				finished <- err
				return
			}
			if err := os.Rename(p+".tmp", p); err != nil {
				finished <- err
				return
			}
		}
		finished <- nil
	}()
	for range 100 {
		if v, e := r.ReadPreview(t.Context(), "target"); e == nil || v.Text != "" {
			t.Errorf("accepted replacement %+v", v)
		}
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}
