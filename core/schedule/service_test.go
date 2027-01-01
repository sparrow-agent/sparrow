package schedule

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
)

var epoch = time.Date(2026, 3, 7, 6, 0, 0, 0, time.UTC)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, exec Executor) (*Service, Config, *time.Time) {
	t.Helper()
	t.Setenv("SPARROW_HOME", t.TempDir())
	d, err := ConfirmDirectory(t.TempDir())
	check(t, err)
	now := epoch
	s, err := open(exec, func() time.Time { return now })
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s, Config{Name: "日报", Prompt: " @literal\n", Provider: "example", Model: "model", Directory: d, Plan: Plan{Frequency: Hourly}, Enabled: true}, &now
}

func TestPreview(t *testing.T) {
	for _, tc := range []struct {
		p    Plan
		from time.Time
		want [3]string
	}{
		{Plan{Frequency: Hourly}, epoch, [3]string{"07 07:00 UTC", "07 08:00 UTC", "07 09:00 UTC"}},
		{Plan{Frequency: Daily, Hour: 2, Minute: 30, TimeZone: "America/New_York"}, epoch, [3]string{"07 02:30 EST", "09 02:30 EDT", "10 02:30 EDT"}},
		{Plan{Frequency: Custom, Cron: "30 1 * * *", TimeZone: "America/New_York"}, time.Date(2026, 10, 31, 4, 0, 0, 0, time.UTC), [3]string{"31 01:30 EDT", "01 01:30 EDT", "02 01:30 EST"}},
	} {
		t.Run(string(tc.p.Frequency), func(t *testing.T) {
			times, err := tc.p.Preview(tc.from)
			check(t, err)
			s, c, now := setup(t, nil)
			*now = tc.from
			c.Plan = tc.p
			j, err := s.Create(c)
			check(t, err)
			a := runnerStore{s.store, s, t.Context()}
			for i, at := range times {
				if at.Format("02 15:04 MST") != tc.want[i] || !j.NextFireAt.Equal(at) {
					t.Fatalf("preview %v, job %v", times, j)
				}
				*now = at
				if len(a.DrainDue(at, true)) != 1 {
					t.Fatal("not due")
				}
				j, err = s.Get(j.ID)
				check(t, err)
			}
		})
	}
}

func TestInvalidPlan(t *testing.T) {
	s, c, _ := setup(t, nil)
	for _, p := range []Plan{
		{}, {Frequency: Daily}, {Frequency: Daily, Hour: 24, TimeZone: "UTC"}, {Frequency: Daily, Minute: -1, TimeZone: "UTC"},
		{Frequency: Custom, Cron: "0 * * * * *", TimeZone: "UTC"}, {Frequency: Custom, Cron: "* * * * *", TimeZone: "Local"},
		{Frequency: Custom, Cron: "0 0 31 2 *", TimeZone: "UTC"}, {Frequency: Custom, Cron: "0 0 * * *", TimeZone: "Invalid/Zone"},
	} {
		c.Plan = p
		if _, err := p.Preview(epoch); err == nil {
			t.Errorf("preview accepted %+v", p)
		}
		if _, err := s.Create(c); err == nil {
			t.Errorf("created %+v", p)
		}
	}
}

func TestPersistence(t *testing.T) {
	s, c, now := setup(t, nil)
	cli := sdk.DefaultPath()
	check(t, os.WriteFile(cli, []byte("untouched"), 0600))
	other, err := Open(nil)
	if err != ErrStorage {
		t.Fatal("second writer admitted")
	}
	defer other.Close()
	events, cancel := s.Subscribe()
	defer cancel()
	<-events
	j, err := s.Create(c)
	check(t, err)
	select {
	case <-events:
	default:
		t.Fatal("no event")
	}
	check(t, s.SetEnabled(j.ID, false))
	*now = now.Add(2 * time.Hour)
	check(t, s.SetEnabled(j.ID, true))
	j, err = s.Get(j.ID)
	check(t, err)
	if !j.NextFireAt.Equal(now.Add(time.Hour)) {
		t.Fatal(j)
	}
	c.Plan = Plan{Frequency: Daily, Hour: 10, Minute: 15, TimeZone: "Asia/Shanghai"}
	c.Name = "新名称"
	j, err = s.Update(j.ID, c)
	check(t, err)
	check(t, s.Close())
	check(t, other.Retry())
	tasks, err := other.List()
	check(t, err)
	if len(tasks) != 1 || tasks[0].Config != c || !tasks[0].NextFireAt.Equal(j.NextFireAt) {
		t.Fatal(tasks)
	}
	info, err := os.Stat(filepath.Join(os.Getenv("SPARROW_HOME"), "desktop-schedules.json"))
	check(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	check(t, other.Delete(j.ID))
	check(t, other.Close())
	again, err := Open(nil)
	check(t, err)
	defer again.Close()
	if _, err = again.Get(j.ID); err != ErrMissing {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cli)
	check(t, err)
	if string(data) != "untouched" {
		t.Fatal("CLI file changed")
	}
}

func TestCorruptStore(t *testing.T) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	path := filepath.Join(os.Getenv("SPARROW_HOME"), "desktop-schedules.json")
	for _, bad := range []string{"", "{", "{\"version\":2,\"jobs\":[]}", "{\"version\":1,\"jobs\":[null]}"} {
		check(t, os.WriteFile(path, []byte(bad), 0600))
		s, err := Open(nil)
		if err != ErrStorage {
			t.Fatalf("accepted %q", bad)
		}
		if _, err = s.Create(Config{}); err != ErrStorage {
			t.Fatal(err)
		}
		if err = s.Run(t.Context()); err != ErrStorage {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		check(t, err)
		if string(data) != bad {
			t.Fatal("overwritten")
		}
		check(t, os.Remove(path))
		check(t, s.Retry())
		check(t, s.Close())
	}
}

func TestHistory(t *testing.T) {
	count := 0
	s, c, now := setup(t, func(ctx context.Context, j Invocation) (string, error) {
		count++
		if count == 22 {
			return "failed", errors.New("sensitive output")
		}
		return fmt.Sprint(count), nil
	})
	c.Enabled = false
	j, err := s.Create(c)
	check(t, err)
	for range 21 {
		*now = now.Add(time.Second)
		check(t, s.RunNow(t.Context(), j.ID))
	}
	if err := s.RunNow(t.Context(), j.ID); err != ErrExecution {
		t.Fatal(err)
	}
	got, err := s.Get(j.ID)
	check(t, err)
	h := got.History
	if !j.NextFireAt.Equal(got.NextFireAt) || len(h) != 20 || h[0].SessionID != "3" || h[19].Error != ErrExecution.Error() || h[19].SessionID != "failed" {
		t.Fatal(got)
	}
	h[0].SessionID = "changed"
	got, _ = s.Get(j.ID)
	if got.History[0].SessionID != "3" {
		t.Fatal("aliased snapshot")
	}
}
