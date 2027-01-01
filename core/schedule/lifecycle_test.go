package schedule

import (
	"context"
	"testing"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

func TestQuitGate(t *testing.T) {
	started := make(chan struct{})
	s, c, _ := setup(t, func(ctx context.Context, run Invocation) (string, error) {
		run.bind("abc")
		close(started)
		<-ctx.Done()
		return "abc", ctx.Err()
	})
	j, err := s.Create(c)
	check(t, err)
	if uses, err := s.DirectoryUses(); err != nil || len(uses) != 1 {
		t.Fatal(uses, err)
	}
	done := make(chan error, 1)
	go func() { done <- s.RunNow(t.Context(), j.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no start")
	}
	check(t, s.SetEnabled(j.ID, false))
	if uses, err := s.DirectoryUses(); err != nil || len(uses) != 1 {
		t.Fatal(uses, err)
	}
	ids, err := s.Pause()
	check(t, err)
	if len(ids) != 1 || ids[0] != "abc" {
		t.Fatal(ids)
	}
	s.Resume()
	select {
	case <-done:
		t.Fatal("canceling quit stopped job")
	default:
	}
	_, err = s.Pause()
	check(t, err)
	check(t, s.Drain(t.Context()))
	if err := <-done; err != ErrAborted {
		t.Fatal(err)
	}
	if s.RunNow(t.Context(), j.ID) != ErrBusy {
		t.Fatal("admitted during drain")
	}
	got, err := s.Get(j.ID)
	check(t, err)
	if got.Running || got.History[0].Status != sdk.RunStatusFailed || got.History[0].Error != ErrAborted.Error() {
		t.Fatal(got)
	}
	if uses, err := s.DirectoryUses(); err != nil || len(uses) != 0 {
		t.Fatal(uses, err)
	}
}

func TestApprovalAcrossTick(t *testing.T) {
	started := make(chan struct{})
	decision := make(chan bool)
	s, c, now := setup(t, func(ctx context.Context, run Invocation) (string, error) {
		run.bind("waiting")
		close(started)
		select {
		case <-ctx.Done():
			return "waiting", ctx.Err()
		case <-decision:
			return "waiting", nil
		}
	})
	j, err := s.Create(c)
	check(t, err)
	done := make(chan error, 1)
	go func() { done <- s.RunNow(t.Context(), j.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no start")
	}
	*now = j.NextFireAt
	a := runnerStore{s.store, s, t.Context()}
	if len(a.DrainDue(*now, true)) != 0 {
		t.Fatal("duplicate during approval")
	}
	got, err := s.Get(j.ID)
	check(t, err)
	if got.ActiveSession != "waiting" || !got.NextFireAt.After(*now) || !got.Running {
		t.Fatal(got)
	}
	decision <- false
	check(t, <-done)
	got, err = s.Get(j.ID)
	check(t, err)
	if len(got.History) != 1 || got.History[0].Status != sdk.RunStatusSucceeded {
		t.Fatal(got)
	}
}

func TestFailureWithoutSession(t *testing.T) {
	events := make(chan string, 1)
	s, c, _ := setup(t, func(context.Context, Invocation) (string, error) { return "", ErrCreate })
	s.OnStartFailure(func(id string) { events <- id })
	j, err := s.Create(c)
	check(t, err)
	if err := s.RunNow(t.Context(), j.ID); err != ErrCreate {
		t.Fatal(err)
	}
	select {
	case id := <-events:
		if id != j.ID {
			t.Fatal(id)
		}
	case <-time.After(time.Second):
		t.Fatal("missing failure")
	}
}

func TestRemovalExcludesConfiguration(t *testing.T) {
	s, c, _ := setup(t, nil)
	c.Enabled = false
	j, err := s.Create(c)
	check(t, err)
	release, err := workspace.ReserveRemoval()
	check(t, err)
	defer release()
	if s.SetEnabled(j.ID, true) != workspace.ErrRemoving {
		t.Fatal("enabled during removal")
	}
	if _, err = s.Update(j.ID, c); err != workspace.ErrRemoving {
		t.Fatal("edited during removal")
	}
	if _, err = s.Create(c); err != workspace.ErrRemoving {
		t.Fatal("created during removal")
	}
}
