package state

import (
	"context"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/core/gitx"
	ws "github.com/sparrow-agent/sparrow/core/workspace"
	"testing"
	"time"
)

func TestReviewGroups(t *testing.T) {
	s := gitx.Snapshot{Head: "head", Files: []gitx.File{{Path: "a", XY: "MM"}, {Path: "b", XY: "M.", Net: true}, {Path: "c", Untracked: true, XY: "??"}}}
	for mode, want := range []int{1, 2, 1, 1} {
		if n := len(group(s, gitx.Mode(mode))); n != want {
			t.Fatal(mode, n)
		}
	}
	if preferred(s, "a") != gitx.Net || preferred(s, "c") != gitx.NewFile {
		t.Fatal("wrong default")
	}
	s.Head = ""
	if preferred(s, "a") != gitx.Unstaged || preferred(s, "b") != gitx.Staged {
		t.Fatal("unborn")
	}
}

func TestReviewCancellation(t *testing.T) {
	var f *Files
	tt := ui.NewTester(func() { f = NewFiles(); ui.OnCleanup(f.Dispose) }, 800, 600)
	defer tt.Close()
	tt.Frame()
	wait := func(ok func() bool) {
		t.Helper()
		for range 500 {
			tt.Frame()
			if ok() {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("timeout")
	}
	r := f.Review
	r.status = func(context.Context, *ws.Root) (gitx.Snapshot, error) {
		return gitx.Snapshot{Head: "commit", Files: []gitx.File{{Path: "first", Net: true}, {Path: "last", Net: true}}}, nil
	}
	gate := make(chan struct{})
	done := make(chan struct{})
	r.compare = func(_ context.Context, _ *ws.Root, _ gitx.Snapshot, _ gitx.Mode, p string) (gitx.Comparison, error) {
		if p == "first" {
			<-gate
			defer close(done)
		}
		return gitx.Comparison{Notice: p}, nil
	}
	f.Start(FileTarget{Dir: t.TempDir()}, true)
	r.Open("first")
	wait(func() bool { return r.Path.Peek() == "first" })
	r.Choose("last")
	wait(func() bool { return r.Diff.Peek() != nil })
	close(gate)
	<-done
	tt.Frame()
	if r.Diff.Peek().Notice != "last" {
		t.Fatal("late diff")
	}
	r.Hide(true)
	r.Refresh()
	if !r.pending || r.loading {
		t.Fatal("hidden query")
	}
	r.Hide(false)
	f.Exit()
	tt.Frame()
	if r.Visible.Peek() || r.Diff.Peek() != nil || r.Snapshot.Peek() != nil {
		t.Fatal("stale result")
	}
}

func TestReviewReactivation(t *testing.T) {
	var f *Files
	tt := ui.NewTester(func() {
		f = NewFiles()
		ui.OnCleanup(f.Dispose)
		f.Review.WatchActivation(ui.Current())
	}, 800, 600)
	defer tt.Close()
	tt.Frame()
	wait := func(ok func() bool) {
		t.Helper()
		for range 500 {
			tt.Frame()
			if ok() {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("timeout")
	}
	r := f.Review
	calls := make(chan struct{}, 8)
	gate := make(chan struct{})
	r.status = func(context.Context, *ws.Root) (gitx.Snapshot, error) {
		calls <- struct{}{}
		switch len(calls) {
		case 1:
			return gitx.Snapshot{}, gitx.ErrNoRepo
		case 2:
			<-gate
		}
		return gitx.Snapshot{Head: "commit"}, nil
	}
	f.Start(FileTarget{Dir: t.TempDir()}, true)
	r.Open("")
	wait(func() bool { return r.Message.Peek() == gitx.ErrNoRepo.Error() })
	activate := func() { tt.SetWindowActive(false); tt.Frame(); tt.SetWindowActive(true); tt.Frame() }
	activate()
	wait(func() bool { return len(calls) == 2 })
	activate()
	activate()
	close(gate)
	wait(func() bool { return r.Snapshot.Peek() != nil })
	if len(calls) != 3 {
		t.Fatal(len(calls))
	}
}
