package schedule

import (
	"errors"
	"time"
)

var ErrPreviewExpired = errors.New("执行时间已变化，请继续编辑并重新预览")

// Confirmation binds the preview to both the proposed edit and the schedule
// seen under the dispatch lock. A tick may consume that slot before Save.
type Confirmation struct {
	config Config
	id     string
	before Config
	next   time.Time
	times  [3]time.Time
}

func (v Confirmation) Times() [3]time.Time { return v.times }

func (s *Service) PreviewEdit(previous *Task, c Config) (Confirmation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := Confirmation{config: c}
	if err := s.ready(); err != nil {
		return v, err
	}
	in, err := c.input()
	if err != nil {
		return v, err
	}
	base := s.now()
	if previous != nil {
		j, err := s.lookup(previous.ID)
		if err != nil {
			return v, err
		}
		if config(j) != previous.Config {
			return v, ErrStale
		}
		if s.active[j.ID] != nil {
			return v, ErrBusy
		}
		v.id, v.before, v.next = j.ID, previous.Config, j.NextFireAt
		if j.Kind == in.Kind && j.IntervalSeconds == in.IntervalSeconds && j.Cron == in.Cron && j.TimeZone == in.TimeZone && j.NextFireAt.After(base) {
			// Preview uses an exclusive lower bound. Hourly intervals are relative,
			// while cron must preserve the actual wall-clock slot (including DST).
			base = j.NextFireAt.In(base.Location()).Add(-time.Second)
			if c.Plan.Frequency == Hourly {
				base = base.Add(time.Second - time.Hour)
			}
		}
	}
	v.times, err = c.Plan.Preview(base)
	return v, err
}

func (s *Service) Save(v Confirmation) (Task, error) {
	if v.id == "" {
		return s.create(v.config, &v)
	}
	return s.update(v.id, v.config, &v.before, &v)
}
