package state

import (
	"context"
	"github.com/egoist/mygo/ui"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type delayedFiles struct {
	gate  chan struct{}
	calls chan string
	name  string
}

func (f delayedFiles) ReadDir(_ context.Context, p string) (ws.Listing, error) {
	f.calls <- p
	<-f.gate
	return ws.Listing{Entries: []ws.Entry{{Path: f.name}}}, nil
}
func (f delayedFiles) ReadPreview(context.Context, string) (ws.Preview, error) {
	return ws.Preview{}, nil
}
func (f delayedFiles) Close() error { return nil }
func TestFilesNavigation(t *testing.T) {
	var f *Files
	tt := ui.NewTester(func() { f = NewFiles(); ui.OnCleanup(f.Dispose) }, 800, 600)
	defer tt.Close()
	tt.Frame()
	for _, name := range []string{"A", "B", "A"} {
		fake := delayedFiles{make(chan struct{}), make(chan string, 2), name}
		f.open = func(string) (fileSource, error) { return fake, nil }
		f.Start(FileTarget{Dir: name}, true)
		for range 100 {
			tt.Frame()
			if len(fake.calls) > 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		f.Load(".")
		close(fake.gate)
		if len(fake.calls) != 1 {
			t.Fatal(len(fake.calls))
		}
	}
	for range 100 {
		tt.Frame()
		if len(f.Children(".")) > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if a := f.Children("."); len(a) != 1 || a[0].Path != "A" {
		t.Fatal(a)
	}
	f.Exit()
}

type previewFiles struct {
	delayedFiles
	reads chan string
	slow  chan struct{}
}

func (f previewFiles) ReadPreview(_ context.Context, p string) (ws.Preview, error) {
	f.reads <- p
	if p == "slow" {
		<-f.slow
	}
	return ws.Preview{Path: p, Text: p, Lines: 1}, nil
}
func TestPreviewOrder(t *testing.T) {
	var f *Files
	tt := ui.NewTester(func() { f = NewFiles(); ui.OnCleanup(f.Dispose) }, 800, 600)
	defer tt.Close()
	tt.Frame()
	fake := previewFiles{delayedFiles{make(chan struct{}), make(chan string, 4), "slow"}, make(chan string, 4), make(chan struct{})}
	close(fake.gate)
	f.open = func(string) (fileSource, error) { return fake, nil }
	target := FileTarget{Dir: "default"}
	f.Start(target, false)
	tt.Frame()
	if f.source != nil || len(fake.calls) > 0 || !f.Confirm.Peek() {
		t.Fatal("opened unconfirmed target")
	}
	f.Start(target, true)
	for range 200 {
		tt.Frame()
		if f.source != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if f.source == nil {
		t.Fatal("root not opened")
	}
	f.Read("slow", 1)
	f.Read("fast", 2)
	close(fake.slow)
	for range 200 {
		tt.Frame()
		if f.Preview.Peek().Data != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if v := f.Preview.Peek(); v.Data == nil || v.Data.Text != "fast" || v.Notice == "" || v.Line != 0 {
		t.Fatal(v)
	}
	f.Exit()
}

func TestReopenChangedDirectory(t *testing.T) {
	for _, report := range []bool{false, true} {
		t.Run(map[bool]string{true: "during", false: "between"}[report], func(t *testing.T) {
			var f *Files
			tt := ui.NewTester(func() { f = NewFiles(); ui.OnCleanup(f.Dispose) }, 800, 600)
			defer tt.Close()
			tt.Frame()
			wait := func(done func() bool) {
				t.Helper()
				for range 500 {
					tt.Frame()
					if done() {
						return
					}
					time.Sleep(time.Millisecond)
				}
				t.Fatal("timeout", f.Message.Peek())
			}
			d := t.TempDir()
			p := filepath.Join(d, "project")
			other := t.TempDir()
			if e := os.Mkdir(p, 0700); e != nil {
				t.Fatal(e)
			}
			for _, dir := range []string{p, other} {
				if e := os.WriteFile(filepath.Join(dir, "a"), []byte(dir), 0600); e != nil {
					t.Fatal(e)
				}
			}
			target := FileTarget{Session: "s", Dir: p}
			f.Start(target, true)
			wait(func() bool { return len(f.Children(".")) > 0 })
			f.Read("a", 0)
			wait(func() bool { return f.Preview.Peek().Data != nil })
			if !report {
				f.Exit()
			}
			if e := os.Rename(p, p+".old"); e != nil {
				t.Fatal(e)
			}
			if e := os.Symlink(other, p); e != nil {
				t.Fatal(e)
			}
			if report {
				f.Refresh()
				wait(func() bool { return f.revoked })
				f.Exit()
			}
			f.Start(target, true)
			wait(func() bool { return f.Confirm.Peek() })
			if f.source != nil || f.Preview.Peek() != nil || f.Actual.Peek() == "" {
				t.Fatal("replacement read")
			}
			f.ConfirmRoot()
			wait(func() bool { return len(f.Children(".")) > 0 })
			if f.Preview.Peek() != nil || f.Last != "" {
				t.Fatal("restored stale preview")
			}
		})
	}
}
