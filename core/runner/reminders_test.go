package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
)

func (f *fakeSession) NextReminderFire() time.Time {
	f.reminderMu.Lock()
	defer f.reminderMu.Unlock()
	return f.fire
}
func (f *fakeSession) ClaimDueReminders(now time.Time) []string {
	f.reminderMu.Lock()
	if f.fire.IsZero() || f.fire.After(now) {
		f.reminderMu.Unlock()
		return nil
	}
	due := f.prompts
	f.fire = time.Time{}
	f.prompts = nil
	f.reminderMu.Unlock()
	if f.claimHook != nil {
		f.claimHook()
	}
	f.emit(agent.ReminderUpdateEvent{Action: "claimed"})
	return due
}

func (f *fakeSession) schedule(at time.Time, prompts ...string) {
	f.reminderMu.Lock()
	f.fire, f.prompts = at, prompts
	f.reminderMu.Unlock()
	f.emit(agent.ReminderUpdateEvent{Action: "created", NextFireAt: at, PendingCount: len(prompts)})
}

func reminderFixture(t *testing.T) (*SessionManager, *fakeSession, chan string) {
	t.Helper()
	calls := make(chan string, 10)
	m := newTestManager(t, session.NewMemoryStore(), trust.NewMemoryManager(), time.Now, func(f *fakeSession) {
		f.streamHook = func(_ context.Context, _ *fakeSession, parts []agent.ContentPart) (string, error) {
			if len(parts) != 1 {
				t.Errorf("unexpected parts: %v", parts)
			}
			calls <- parts[0].Text
			if parts[0].Text == "fail" {
				return "", errors.New("failure")
			}
			return "ok", nil
		}
	})
	snap, err := m.CreateSession(t.Context(), CreateOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return m, m.getSession(snap.SessionID).handle().(*fakeSession), calls
}

func receiveReminder[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case x := <-ch:
		return x
	case <-time.After(4 * time.Second):
		t.Fatal("timeout waiting for reminder")
		panic("unreachable")
	}
}

func TestIdleReminderQueue(t *testing.T) {
	m, f, calls := reminderFixture(t)
	outcomes := make(chan GlobalEvent, 10)
	off := m.SubscribeGlobal(func(e GlobalEvent) {
		if e.Outcome != "" {
			outcomes <- e
		}
	})
	defer off()
	prompts := []string{"/command @missing @image:/missing.png", "!echo test", "fail"}
	f.schedule(time.Now().Add(15*time.Millisecond), prompts...)
	var last uint64
	for _, p := range prompts {
		if got := receiveReminder(t, calls); got != p {
			t.Fatalf("got %q, want %q", got, p)
		}
		ev := receiveReminder(t, outcomes)
		want := RunCompleted
		if p == "fail" {
			want = RunFailed
		}
		if ev.Outcome != want || ev.RunID <= last {
			t.Fatal(ev)
		}
		last = ev.RunID
	}
	if m.ActiveStatuses()[f.id].HasReminders || len(calls) > 0 {
		t.Fatal("extra delivery")
	}
}

func TestReminderGuardAndReaper(t *testing.T) {
	m, f, calls := reminderFixture(t)
	checked := make(chan bool, 1)
	m.SetReminderGuard(func(context.Context, string, func()) bool { checked <- true; return false })
	f.schedule(time.Now(), "follow")
	receiveReminder(t, checked)
	m.PauseReminders()
	ms := m.getSession(f.id)
	ms.mu.Lock()
	ms.lastActiveAt = time.Now().Add(-time.Hour)
	ms.mu.Unlock()
	if m.reapOnce() != 0 || f.NextReminderFire().IsZero() || len(calls) != 0 {
		t.Fatal("blocked reminder lost")
	}
	uses, err := m.DirectoryUses()
	if err != nil || len(uses) != 1 || !strings.Contains(uses[0].Reason, "提醒") {
		t.Fatal(uses, err)
	}
	m.SetReminderGuard(nil)
	m.ResumeReminders()
	if receiveReminder(t, calls) != "follow" {
		t.Fatal("wrong prompt")
	}
}

func TestReminderDuringManualRun(t *testing.T) {
	m, f, calls := reminderFixture(t)
	f.streamHook = func(_ context.Context, f *fakeSession, p []agent.ContentPart) (string, error) {
		calls <- p[0].Text
		f.schedule(time.Now(), "busy")
		ms := m.getSession(f.id)
		ms.mu.Lock()
		armed := ms.reminders.timer != nil
		ms.mu.Unlock()
		if armed || !slices.Equal(f.ClaimDueReminders(time.Now()), []string{"busy"}) {
			t.Error("busy delivery was not exclusive")
		}
		return "ok", nil
	}
	if err := m.Send(t.Context(), f.id, SendRequest{Text: "manual"}); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, m, f.id)
	if len(calls) != 1 || m.ActiveStatuses()[f.id].HasReminders {
		t.Fatal("duplicate")
	}
}

func TestReminderTeardown(t *testing.T) {
	for _, op := range []string{"reload", "close", "delete"} {
		t.Run(op, func(t *testing.T) {
			m, f, calls := reminderFixture(t)
			f.schedule(time.Now().Add(time.Hour), "pending")
			ms := m.getSession(f.id)
			ms.mu.Lock()
			gen := ms.reminders.generation
			ms.mu.Unlock()
			var err error
			switch op {
			case "reload":
				_, err = m.ReloadSession(t.Context(), f.id)
			case "delete":
				err = m.DeleteSession(t.Context(), f.id)
			case "close":
				err = m.Close(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
			ms.wakeReminder(gen)
			ms.mu.Lock()
			defer ms.mu.Unlock()
			if ms.reminders.timer != nil || len(calls) != 0 {
				t.Fatal("stale timer survived")
			}
		})
	}
}

func TestReminderDirectoryReplacement(t *testing.T) {
	m, f, calls := reminderFixture(t)
	if err := os.Rename(f.cwd, f.cwd+"-old"); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(f.cwd + "-old")
	if err := os.Mkdir(f.cwd, 0700); err != nil {
		t.Fatal(err)
	}
	warned := make(chan bool, 1)
	off := m.SubscribeGlobal(func(e GlobalEvent) {
		if e.Status != nil && e.Status.ReminderWarning != "" {
			warned <- true
		}
	})
	defer off()
	f.schedule(time.Now(), "blocked")
	receiveReminder(t, warned)
	if f.NextReminderFire().IsZero() || len(calls) > 0 {
		t.Fatal("consumed after directory replacement")
	}
}

func TestReminderBusyRetry(t *testing.T) {
	m, f, calls := reminderFixture(t)
	first := true
	f.streamHook = func(_ context.Context, f *fakeSession, parts []agent.ContentPart) (string, error) {
		if first {
			first = false
			return "", agent.ErrSessionBusy
		}
		f.emit(agent.AgentStartEvent{SessionID: f.id})
		calls <- parts[0].Text
		return "ok", nil
	}
	idle := make(chan bool, 2)
	off := m.SubscribeGlobal(func(e GlobalEvent) {
		if e.Status != nil && e.Status.State == StateIdle && e.Status.HasReminders && e.Outcome == "" && f.NextReminderFire().IsZero() {
			select {
			case idle <- true:
			default:
			}
		}
	})
	defer off()
	m.PauseReminders()
	f.schedule(time.Now(), "retry")
	m.ResumeReminders()
	receiveReminder(t, idle)
	m.PauseReminders()
	m.ResumeReminders()
	if receiveReminder(t, calls) != "retry" {
		t.Fatal("lost claimed prompt")
	}
	waitIdle(t, m, f.id)
	snap, _ := m.Snapshot(f.id)
	n := 0
	for _, it := range snap.Timeline.Items {
		if it.User != nil {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("got %d reminder messages", n)
	}
}

// Drive the public SDK through a scripted OpenAI stream. All scenarios
// make three model calls: tool creation, tool result, and reminder. Only
// the idle scenarios require a second runner operation.
func TestReminderSDK(t *testing.T) {
	for _, mode := range []string{"busy", "idle", "interval", "append-failure"} {
		t.Run(mode, func(t *testing.T) { testSDKDelivery(t, mode) })
	}
}
func testSDKDelivery(t *testing.T, mode string) {
	t.Setenv("SPARROW_HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "fixture")
	var calls atomic.Int32
	now := time.Now().UTC()
	due := now.Add(time.Hour)
	if mode == "busy" {
		due = now.Add(-time.Minute)
	}
	at := due.Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		switch calls.Add(1) {
		case 1:
			if !strings.Contains(string(body), "Fires automatically") {
				t.Error("host wakeup mode missing")
			}
			args := fmt.Sprintf(`{"at":%q,"prompt":"@image:/missing.png"}`, at)
			if mode == "interval" {
				args = `{"every_seconds":300,"prompt":"@image:/missing.png"}`
			}
			fmt.Fprintf(w, `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"private-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"schedule_create","arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", args)
			return
		case 3:
			if !strings.Contains(string(body), `"content":"@image:/missing.png"`) {
				t.Error("plain text missing")
			}
		}
		fmt.Fprint(w, `data: {"id":"chatcmpl_2","object":"chat.completion.chunk","model":"private-model","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config.Config{Model: "private-model", Models: []config.ModelEntry{{ID: "private-model", Provider: "openai", BaseURL: srv.URL + "/v1", Protocol: "openai"}}}
	var fast atomic.Bool
	store := &reminderStore{Store: session.NewMemoryStore()}
	m, err := NewManager(Options{SessionStore: store, ConfigStore: config.NewMemoryStore(cfg), Catalog: config.NewCatalog(cfg.Models), Clock: func() time.Time {
		if fast.Load() {
			return now.Add(2 * time.Hour)
		}
		return now
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	snap, err := m.CreateSession(t.Context(), CreateOptions{Cwd: t.TempDir(), Model: cfg.Model, Provider: "openai", Title: "reminder"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan GlobalEvent, 4)
	off := m.SubscribeGlobal(func(e GlobalEvent) {
		if e.Outcome != "" {
			done <- e
		}
	})
	defer off()
	if err = m.Send(t.Context(), snap.SessionID, SendRequest{Text: "schedule"}); err != nil {
		t.Fatal(err)
	}
	first := receiveReminder(t, done)
	defer func() {
		live, err := m.Snapshot(snap.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		reopened, err := m.ReloadSession(t.Context(), snap.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, view := range []*SessionSnapshot{live, reopened} {
			var rows []string
			for _, it := range view.Timeline.Items {
				if it.User != nil {
					if it.EntryID == "" {
						t.Errorf("unbound user %q", it.User.Text)
					}
					if it.User.Text == "@image:/missing.png" {
						ids = append(ids, it.EntryID)
					}
					rows = append(rows, it.User.Text)
				} else if it.Assistant != nil && it.Assistant.Text != "" {
					rows = append(rows, it.Assistant.Text)
				}
			}
			expected := []string{"schedule", "ok"}
			if mode != "append-failure" {
				expected = append(expected, "@image:/missing.png", "ok")
			}
			if !slices.Equal(rows, expected) {
				t.Errorf("rows %q, want %q", rows, expected)
			}
		}
		if mode != "append-failure" && (len(ids) != 2 || ids[0] != ids[1]) {
			t.Errorf("reminder ids %v", ids)
		}
	}()
	if mode == "busy" {
		if first.Outcome != RunCompleted || first.Status.HasReminders || calls.Load() != 3 {
			t.Fatalf("busy run %s (%d requests): %+v", first.Outcome, calls.Load(), first.Status)
		}
		return
	}
	if first.Outcome != RunCompleted || !first.Status.HasReminders {
		t.Fatalf("first run %s (%d requests): %+v", first.Outcome, calls.Load(), first.Status)
	}
	m.PauseReminders()
	store.reject.Store(mode == "append-failure")
	fast.Store(true)
	m.ResumeReminders()
	second := receiveReminder(t, done)
	if mode == "append-failure" {
		if second.Outcome != RunFailed || calls.Load() != 2 {
			t.Fatalf("failed append: %+v", second)
		}
		return
	}
	if second.Outcome != RunCompleted || second.Status.HasReminders != (mode == "interval") || calls.Load() != 3 {
		t.Fatalf("wake %s (%d requests): %+v", second.Outcome, calls.Load(), second.Status)
	}
}

func TestReminderConflict(t *testing.T) {
	m, f, calls := reminderFixture(t)
	if err := f.appendEntry(session.Entry{ID: "external", Timestamp: time.Now(), Type: session.EntryTypeMessage, Message: &session.Message{Role: session.RoleUser, Content: []session.ContentBlock{{Type: session.ContentTypeText, Text: "external"}}}}); err != nil {
		t.Fatal(err)
	}
	conflict := make(chan bool, 1)
	off := m.SubscribeGlobal(func(e GlobalEvent) {
		if e.Status != nil && e.Status.HasConflict {
			conflict <- true
		}
	})
	defer off()
	f.schedule(time.Now(), "blocked")
	receiveReminder(t, conflict)
	if f.NextReminderFire().IsZero() || len(calls) != 0 {
		t.Fatal("reminder consumed during conflict")
	}
}

func TestReminderManualSendWinsDuringGuard(t *testing.T) {
	m, f, calls := reminderFixture(t)
	checking, release := make(chan struct{}), make(chan struct{})
	m.SetReminderGuard(func(ctx context.Context, _ string, _ func()) bool {
		close(checking)
		select {
		case <-release:
			return true
		case <-ctx.Done():
			return false
		}
	})
	f.schedule(time.Now(), "later")
	receiveReminder(t, checking)
	m.SetReminderGuard(nil)
	if err := m.Send(t.Context(), f.id, SendRequest{Text: "manual"}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if receiveReminder(t, calls) != "manual" || receiveReminder(t, calls) != "later" {
		t.Fatal("unexpected order")
	}
	waitIdle(t, m, f.id)
	if len(calls) != 0 || m.ActiveStatuses()[f.id].HasReminders {
		t.Fatal("stale timer delivered twice")
	}
}

func TestReminderEditingDuringPreflight(t *testing.T) {
	m, f, calls := reminderFixture(t)
	var checks atomic.Int32
	blocked := make(chan struct{})
	m.SetReminderGuard(func(context.Context, string, func()) bool {
		switch checks.Add(1) {
		case 1:
			return true
		case 2:
			close(blocked)
		}
		return false
	})
	f.schedule(time.Now(), "wait")
	receiveReminder(t, blocked)
	m.PauseReminders()
	if f.NextReminderFire().IsZero() || len(calls) != 0 {
		t.Fatal("claimed while editing")
	}
	m.SetReminderGuard(nil)
	m.ResumeReminders()
	if receiveReminder(t, calls) != "wait" {
		t.Fatal("deferred prompt lost")
	}
}

type reminderStore struct {
	session.Store
	reject atomic.Bool
}

func (s *reminderStore) Append(id string, entries ...session.Entry) ([]session.Entry, error) {
	if s.reject.Load() {
		return nil, errors.New("append refused")
	}
	return s.Store.Append(id, entries...)
}

func TestReminderEditingDuringClaim(t *testing.T) {
	m, f, calls := reminderFixture(t)
	claimed, release, denied := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	f.claimHook = func() {
		close(claimed)
		select {
		case <-release:
		case <-m.baseCtx.Done():
		}
	}
	var editing atomic.Bool
	m.SetReminderGuard(func(_ context.Context, _ string, admit func()) bool {
		if editing.Load() {
			select {
			case denied <- struct{}{}:
			default:
			}
			return false
		}
		if admit != nil {
			admit()
		}
		return true
	})
	f.schedule(time.Now(), "claimed")
	receiveReminder(t, claimed)
	editing.Store(true)
	close(release)
	receiveReminder(t, denied)
	m.PauseReminders()
	if !m.ActiveStatuses()[f.id].HasReminders || len(calls) > 0 {
		t.Fatal("claimed prompt lost or sent during edit")
	}
	editing.Store(false)
	m.ResumeReminders()
	if receiveReminder(t, calls) != "claimed" {
		t.Fatal("prompt lost")
	}
	waitIdle(t, m, f.id)
	if len(calls) > 0 || m.ActiveStatuses()[f.id].HasReminders {
		t.Fatal("duplicate")
	}
}

func TestReminderBeforeAgentStart(t *testing.T) {
	for _, reason := range []string{"hook", "cancel", "validation"} {
		t.Run(reason, func(t *testing.T) {
			m, f, _ := reminderFixture(t)
			f.streamHook = func(context.Context, *fakeSession, []agent.ContentPart) (string, error) {
				if reason == "hook" {
					f.emit(agent.AgentSettledEvent{Reason: "error", Error: "hook refused"})
				}
				if reason == "cancel" {
					return "", context.Canceled
				}
				return "", errors.New(reason)
			}
			done := make(chan RunOutcome, 1)
			off := m.SubscribeGlobal(func(e GlobalEvent) {
				if e.Outcome != "" {
					done <- e.Outcome
				}
			})
			defer off()
			f.schedule(time.Now(), "unsent")
			if receiveReminder(t, done) == RunCompleted {
				t.Fatal("unexpected success")
			}
			snap, _ := m.Snapshot(f.id)
			for _, it := range snap.Timeline.Items {
				if it.User != nil {
					t.Fatal("unpersisted user")
				}
			}
		})
	}
}
