package runner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

func TestRemovalReservation(t *testing.T) {
	m := newTestManager(t, session.NewMemoryStore(), trust.NewMemoryManager(), time.Now, nil)
	s, e := m.CreateSession(t.Context(), CreateOptions{Cwd: t.TempDir(), Model: "gpt-5"})
	if e != nil {
		t.Fatal(e)
	}
	uses, e := m.DirectoryUses()
	if e != nil || workspace.CheckUses(s.Cwd, uses) == nil {
		t.Fatal(uses, e)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if e = os.Symlink(s.Cwd, alias); e != nil {
		t.Fatal(e)
	}
	if workspace.CheckUses(filepath.Dir(s.Cwd), []workspace.Use{{Path: alias}}) == nil {
		t.Fatal("missed descendant")
	}
	done, e := workspace.ReserveRemoval()
	if e != nil {
		t.Fatal(e)
	}
	defer done()
	if _, e = m.OpenSession(t.Context(), s.SessionID, OpenOptions{}); !errors.Is(e, workspace.ErrRemoving) {
		t.Fatal(e)
	}
	if _, e = m.CreateSession(t.Context(), CreateOptions{Cwd: s.Cwd}); !errors.Is(e, workspace.ErrRemoving) {
		t.Fatal(e)
	}
}
