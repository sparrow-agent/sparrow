package state

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sparrow-agent/sparrow/core/workspace"
)

func TestWindowUsesCachedAndPendingDrafts(t *testing.T) {
	app := NewAppStore(&stubFullAppRunner{}, &fakeSidebarProjects{}, nil)
	defer app.Dispose()
	c := app.Composer
	target := t.TempDir()
	sub := filepath.Join(target, "sub")
	if e := os.Mkdir(sub, 0700); e != nil {
		t.Fatal(e)
	}
	c.SetDraftCwd(t.TempDir())
	c.sessionDirs = map[string]string{"other": sub}
	occupied := func(want bool) {
		t.Helper()
		uses, e := app.DirectoryUses(2)
		if e != nil || (workspace.CheckUses(target, uses) != nil) != want {
			t.Fatal(uses, e)
		}
	}
	occupied(false)
	c.draftsBySession["other"] = "unsent"
	occupied(true)
	delete(c.draftsBySession, "other")
	c.attachmentsBySession["other"] = []*ImageAttachment{{ID: "a"}}
	occupied(true)
	delete(c.attachmentsBySession, "other")
	c.reservedSlotsBySession["other"] = 1
	occupied(true)
	delete(c.reservedSlotsBySession, "other")
	c.submittingBySession["other"] = true
	occupied(true)
	delete(c.submittingBySession, "other")
	occupied(false)
	c.SetDraftCwd(sub)
	occupied(true)
}
