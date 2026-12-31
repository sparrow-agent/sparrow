package state

import (
	"context"
	"github.com/egoist/mygo/ui"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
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
