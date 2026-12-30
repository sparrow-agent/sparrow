//go:build unix

package compose

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReferenceReplacedWithFIFO(t *testing.T) {
	cwd := t.TempDir()
	path := write(t, cwd, "pic.png", "placeholder")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(cwd, "pipe")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(cwd, "link")
	if err := os.Symlink(fifo, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link, path); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"@pipe", "@pic.png"} {
		result := make(chan error, 1)
		go func() { _, err := Resolve(t.Context(), nil, cwd, Input{Text: raw}, Input{}); result <- err }()
		select {
		case err := <-result:
			if err == nil {
				t.Errorf("%s accepted FIFO", raw)
			}
		case <-time.After(time.Second):
			if f, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
			}
			t.Fatal("waiting for FIFO writer")
		}
	}
}

func TestCancelledImageRead(t *testing.T) {
	f, _, err := openReference(write(t, t.TempDir(), "image.png", "invalid"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readImage(ctx, f); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}
