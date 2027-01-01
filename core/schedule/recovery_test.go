package schedule

import (
	"context"
	"testing"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
)

func TestRecoverInterrupted(t *testing.T) {
	s, c, now := setup(t, nil)
	j, err := s.Create(c)
	check(t, err)
	*now = j.NextFireAt
	if len(s.store.DrainDue(*now, true)) != 1 {
		t.Fatal("not claimed")
	}
	check(t, s.store.RecordRun(j.ID, sdk.RunRecord{StartedAt: *now, Status: sdk.RunStatusRunning, SessionID: "kept"}))
	check(t, s.Close())
	for range 2 {
		restart, err := open(nil, func() time.Time { return now.Add(time.Second) })
		check(t, err)
		got, err := restart.Get(j.ID)
		check(t, err)
		if got.Running || !got.NextFireAt.After(*now) || len(got.History) != 1 || got.History[0].Error != "上次运行中断" || got.History[0].SessionID != "kept" || !got.History[0].StartedAt.Equal(*now) {
			t.Fatal(got)
		}
		check(t, restart.Close())
	}
}

func TestConcurrentEdit(t *testing.T) {
	s, c, _ := setup(t, nil)
	j, err := s.Create(c)
	check(t, err)
	check(t, s.SetEnabled(j.ID, false))
	if _, err = s.UpdateCurrent(j, c); err == nil {
		t.Fatal("lost change")
	}
}

func TestStaleManualClick(t *testing.T) {
	s, c, _ := setup(t, func(context.Context, Invocation) (string, error) { return "one", nil })
	j, err := s.Create(c)
	check(t, err)
	check(t, s.RunCurrent(t.Context(), j))
	if s.RunCurrent(t.Context(), j) != ErrStale || s.DeleteCurrent(j) != ErrStale {
		t.Fatal("stale action accepted")
	}
}
