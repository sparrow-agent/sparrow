package state

import (
	"github.com/sparrow-agent/sparrow/core/gitx"
	"testing"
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
