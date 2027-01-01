package schedule

import (
	"testing"
	"time"
)

func TestConfirmedTime(t *testing.T) {
	for _, plan := range []Plan{{Frequency: Hourly}, {Frequency: Daily, Hour: 9, TimeZone: "UTC"}} {
		t.Run(string(plan.Frequency), func(t *testing.T) {
			s, c, now := setup(t, nil)
			c.Plan = plan
			*now = time.Date(2026, 6, 4, 8, 0, 0, 0, time.UTC)
			j, err := s.Create(c)
			check(t, err)
			c.Prompt = "new"
			*now = j.NextFireAt.Add(-time.Second)
			early, err := s.PreviewEdit(&j, c)
			check(t, err)
			if !early.Times()[0].Equal(j.NextFireAt) {
				t.Fatal(early)
			}
			create, err := s.PreviewEdit(nil, c)
			check(t, err)
			*now = j.NextFireAt.Add(5 * time.Second)
			if _, err = s.Save(early); err != ErrPreviewExpired {
				t.Fatal(err)
			}
			if plan.Frequency == Daily {
				if _, err = s.Save(create); err != ErrPreviewExpired {
					t.Fatal(err)
				}
			}
			v, err := s.PreviewEdit(&j, c)
			check(t, err)
			task, err := s.Save(v)
			check(t, err)
			if !task.NextFireAt.Equal(v.Times()[0]) || !task.NextFireAt.After(*now) || task.Prompt != "new" {
				t.Fatal(task, v)
			}
			if _, err = s.Save(v); err == nil {
				t.Fatal("replayed stale edit")
			}
		})
	}
}
