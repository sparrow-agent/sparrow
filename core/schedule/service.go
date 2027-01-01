package schedule

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

var (
	ErrStale       = errors.New("任务已变化，请核对最新状态后重试")
	ErrStorage     = errors.New("定时任务存储不可用，请检查文件后重试")
	ErrMissing     = errors.New("找不到定时任务")
	ErrBusy        = errors.New("任务正在运行")
	ErrIdle        = errors.New("任务未运行")
	ErrClosed      = errors.New("定时任务服务已关闭")
	ErrUnavailable = errors.New("任务执行器不可用")
)

type Task struct {
	completed     int
	ActiveSession string
	ID            string
	Config
	NextFireAt time.Time
	Running    bool
	History    []sdk.RunRecord
}

type Service struct {
	onStartFailure          func(string)
	paused                  atomic.Bool
	mu                      sync.Mutex
	path                    string
	lock                    *os.File
	store                   *sdk.FileStore
	now                     func() time.Time
	execute                 Executor
	watchers                map[chan struct{}]struct{}
	active                  map[string]*execution
	pending                 map[string]sdk.RunRecord
	claimed                 map[string]bool
	rollbackID              string
	polling, closed, failed bool
}

// Open returns a paused, retryable service even on storage errors. Release it
// with Close after stopping Run and waiting for manual calls to finish.
func Open(execute Executor) (*Service, error) {
	return open(execute, time.Now)
}

func open(execute Executor, now func() time.Time) (*Service, error) {
	s := &Service{
		execute: execute, now: now,
		watchers: make(map[chan struct{}]struct{}),
		active:   make(map[string]*execution),
		pending:  make(map[string]sdk.RunRecord),
	}
	if path := sdk.DefaultPath(); path != "" {
		s.path = filepath.Join(filepath.Dir(path), "desktop-schedules.json")
	}
	return s, s.Retry()
}

func (s *Service) load() error {
	if !filepath.IsAbs(s.path) {
		return ErrStorage
	}
	if s.lock == nil {
		if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
			return ErrStorage
		}
		f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return ErrStorage
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			f.Close()
			return ErrStorage
		}
		s.lock = f
	}
	// SDK accepts blank files, null entries and inconsistent ID counters.
	// Reject those before a subsequent mutation can overwrite recoverable data.
	var header struct {
		NextID int               `json:"nextId"`
		Jobs   []json.RawMessage `json:"jobs"`
	}
	if info, err := os.Lstat(s.path); err == nil {
		if !info.Mode().IsRegular() {
			return ErrStorage
		}
		data, err := os.ReadFile(s.path)
		if err != nil || json.Unmarshal(data, &header) != nil || header.Jobs == nil || header.NextID < 0 || header.NextID == math.MaxInt {
			return ErrStorage
		}
	} else if !os.IsNotExist(err) {
		return ErrStorage
	}
	fs, err := sdk.NewFileStore(s.path)
	if err != nil {
		return ErrStorage
	}
	fs.Now = s.now
	jobs := fs.List()
	if len(jobs) != len(header.Jobs) {
		return ErrStorage
	}
	seen := map[string]bool{}
	for _, j := range jobs {
		var n int
		fmt.Sscanf(j.ID, "sched-%d", &n)
		in, err := config(j).input()
		if err != nil || n <= 0 || n > header.NextID || seen[j.ID] || j.ID != fmt.Sprintf("sched-%d", n) || j.NextFireAt.IsZero() ||
			in.Kind != j.Kind || in.Cron != j.Cron || in.TimeZone != j.TimeZone || in.IntervalSeconds != j.IntervalSeconds {
			return ErrStorage
		}
		if _, err = j.NextFire(s.now()); err != nil {
			return ErrStorage
		}
		for _, record := range j.History {
			if record.Status == sdk.RunStatusRunning && record.StartedAt.IsZero() {
				return ErrStorage
			}
		}
		seen[j.ID] = true
	}
	// Only repair after validating the entire file and holding its exclusive
	// lock. A partial repair can be retried: completed rows no longer match.
	for _, job := range jobs {
		for _, record := range job.History {
			if record.Status != sdk.RunStatusRunning {
				continue
			}

			record.FinishedAt = s.now().UTC()
			record.Status = sdk.RunStatusFailed
			record.Error = "上次运行中断"
			if fs.RecordRun(job.ID, record) != nil {
				return ErrStorage
			}
		}
	}
	s.store = fs
	return nil
}

// Retry opens a failed store or flushes missing terminal records. Never reload
// a live store while the SDK runner or an in-flight job holds a reference.
func (s *Service) Retry() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	defer s.notify()
	if s.store == nil {
		if err := s.load(); err != nil {
			return err
		}
	}
	// A failed DrainDue left the schedule unchanged. Force a real atomic
	// save without consuming the due time before allowing another tick.
	if s.rollbackID != "" {
		if _, err := s.store.Update(s.rollbackID, func(*sdk.Job) error { return nil }); err != nil {
			return ErrStorage
		}
		s.rollbackID = ""
	}
	for id, rec := range s.pending {
		if s.store.RecordRun(id, rec) != nil {
			return ErrStorage
		}
		delete(s.pending, id)
	}
	s.failed = false
	return nil
}

func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.polling || len(s.active) > 0 {
		return ErrBusy
	}
	if len(s.pending) > 0 {
		return ErrStorage
	}
	if s.closed {
		return nil
	}
	s.closed = true
	for ch := range s.watchers {
		close(ch)
		delete(s.watchers, ch)
	}
	if s.lock != nil {
		return s.lock.Close()
	}
	return nil
}

// Subscribe coalesces invalidations. Read List after the initial notification
// and each change. Slow subscribers cannot block dispatch or other windows.
func (s *Service) Subscribe() (<-chan struct{}, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan struct{}, 1)
	if s.closed {
		close(ch)
	} else {
		s.watchers[ch] = struct{}{}
		ch <- struct{}{}
	}
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.watchers[ch]; ok {
			delete(s.watchers, ch)
			close(ch)
		}
	}
}

func (s *Service) notify() {
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Service) ready() error {
	if s.closed {
		return ErrClosed
	}
	if s.store == nil || s.failed {
		return ErrStorage
	}
	return nil
}

func (s *Service) snapshot(j sdk.Job) Task {
	task := Task{completed: j.RunCount, ID: j.ID, Config: config(j), NextFireAt: j.NextFireAt, Running: s.active[j.ID] != nil, History: j.History}
	if run := s.active[j.ID]; run != nil {
		task.ActiveSession = run.session
	}
	return task
}

// List also returns the last known snapshots on write failure, so callers
// can still find and abort active jobs while new dispatches are paused.
func (s *Service) List() ([]Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.store == nil {
		return nil, s.ready()
	}
	var tasks []Task
	for _, j := range s.store.List() {
		tasks = append(tasks, s.snapshot(j))
	}
	return tasks, s.ready()
}

func (s *Service) lookup(id string) (sdk.Job, error) {
	if err := s.ready(); err != nil {
		return sdk.Job{}, err
	}
	j, ok := s.store.Get(id)
	if !ok {
		return j, ErrMissing
	}
	return j, nil
}

// Get includes the most recent 20 history entries, oldest first.
func (s *Service) Get(id string) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.lookup(id)
	if err != nil {
		return Task{}, err
	}
	return s.snapshot(j), nil
}

func (s *Service) Create(c Config) (Task, error) { return s.create(c, nil) }

func (s *Service) create(c Config, v *Confirmation) (Task, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return Task{}, gateErr
	}
	defer leave()

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return Task{}, err
	}
	in, err := c.input()
	if err != nil {
		return Task{}, err
	}
	if err = c.Directory.Validate(); err != nil {
		return Task{}, err
	}
	if v != nil && !v.times[0].After(s.now()) {
		return Task{}, ErrPreviewExpired
	}
	j, err := s.store.Create(in)
	if err != nil {
		return Task{}, err
	}
	s.notify()
	return s.snapshot(*j), nil
}

func (s *Service) Update(id string, c Config) (Task, error) {
	return s.update(id, c, nil, nil)
}

// UpdateCurrent protects edits made in a different window while a form
// is open. History changes alone do not invalidate the form.
func (s *Service) UpdateCurrent(previous Task, c Config) (Task, error) {
	return s.update(previous.ID, c, &previous.Config, nil)
}

func (s *Service) update(id string, c Config, expected *Config, v *Confirmation) (Task, error) {
	leave, gateErr := workspace.Admit()
	if gateErr != nil {
		return Task{}, gateErr
	}
	defer leave()

	s.mu.Lock()
	defer s.mu.Unlock()
	prev, err := s.lookup(id)
	if err != nil {
		return Task{}, err
	}
	if expected != nil && config(prev) != *expected {
		return Task{}, errors.New("任务已在其他窗口修改，请重新打开编辑")
	}
	if s.active[id] != nil {
		return Task{}, ErrBusy
	}
	in, err := c.input()
	if err != nil {
		return Task{}, err
	}
	if err = c.Directory.Validate(); err != nil {
		return Task{}, err
	}
	now := s.now()
	if v != nil && (!prev.NextFireAt.Equal(v.next) || !v.times[0].After(now)) {
		return Task{}, ErrPreviewExpired
	}
	j, err := s.store.Update(id, func(j *sdk.Job) error {
		j.Name, j.Prompt, j.Model, j.WorkingDir, j.Metadata = in.Name, in.Prompt, in.Model, in.WorkingDir, in.Metadata
		j.Kind, j.IntervalSeconds, j.Cron, j.TimeZone = in.Kind, in.IntervalSeconds, in.Cron, in.TimeZone
		j.Enabled = c.Enabled
		// A confirmed edit skips an overdue slot even within SDK misfire grace.
		if (v != nil || !prev.Enabled && c.Enabled) && !prev.NextFireAt.After(now) {
			j.NextFireAt = time.Time{}
		}
		return nil
	})
	if err != nil {
		return Task{}, err
	}
	delete(s.claimed, id)
	s.notify()
	return s.snapshot(*j), nil
}

func (s *Service) SetEnabled(id string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.lookup(id)
	if err != nil {
		return err
	}
	if j.Enabled == enabled {
		return nil
	}
	if enabled {
		leave, gateErr := workspace.Admit()
		if gateErr != nil {
			return gateErr
		}
		defer leave()
		if err = config(j).Directory.Validate(); err != nil {
			return err
		}
	}
	if _, err = s.store.SetEnabled(id, enabled); err != nil {
		return ErrStorage
	}
	delete(s.claimed, id)
	s.notify()
	return nil
}

func (s *Service) Delete(id string) error            { return s.remove(id, nil) }
func (s *Service) DeleteCurrent(previous Task) error { return s.remove(previous.ID, &previous) }
func (s *Service) remove(id string, previous *Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.lookup(id)
	if err != nil {
		return err
	}
	if previous != nil && (config(j) != previous.Config || j.RunCount != previous.completed) {
		return ErrStale
	}
	if s.active[id] != nil {
		return ErrBusy
	}
	if !s.store.Delete(id) {
		return ErrStorage
	}
	delete(s.claimed, id)
	s.notify()
	return nil
}
