package runner

import (
	"context"
	"errors"
	"github.com/sparrow-agent/sparrow/core/compose"
	"github.com/sparrow-agent/sparrow/core/gitx"
	"github.com/sparrow-agent/sparrow/core/workspace"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow-agent/agent"
	"github.com/sparrow-agent/sparrow-agent/config"
	"github.com/sparrow-agent/sparrow-agent/session"
	"github.com/sparrow-agent/sparrow-agent/trust"
	"github.com/sparrow-agent/sparrow/core/settings"
)

func TestComposerResolvesBeforeSendingQueuingAndEditing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SPARROW_HOME", t.TempDir())
	tr := trust.NewMemoryManager()
	svc, err := settings.NewService(settings.Options{ConfigStore: config.NewMemoryStore(config.Config{}), TrustMgr: tr})
	if err != nil {
		t.Fatal(err)
	}
	store := session.NewMemoryStore()
	received := make(chan string, 2)
	release := make(chan struct{})
	m := newTestManager(t, store, tr, time.Now, func(f *fakeSession) {
		f.streamHook = func(ctx context.Context, f *fakeSession, parts []agent.ContentPart) (string, error) {
			msg := &session.Message{Role: session.RoleUser}
			for _, part := range parts {
				msg.Content = append(msg.Content, session.ContentBlock{Type: session.ContentTypeText, Text: part.Text})
			}
			text := msg.Text()
			if err := f.appendEntry(session.Entry{Type: session.EntryTypeMessage, Timestamp: time.Now(), Message: msg}); err != nil {
				return "", err
			}
			received <- text
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			f.emit(agent.AgentSettledEvent{Reason: "completed"})
			return "", nil
		}
	})
	m.extensions = svc
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	snap, err := m.CreateSession(ctx, CreateOptions{Cwd: t.TempDir(), Model: "gpt-5"})
	if err != nil {
		t.Fatal(err)
	}
	dir, sid := snap.Cwd, snap.SessionID
	if err := tr.SetDecision(dir, trust.Trusted); err != nil {
		t.Fatal(err)
	}
	prompts := filepath.Join(dir, ".sparrow", "prompts")
	if err := os.MkdirAll(prompts, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prompts, "inspect.md"), []byte("inspect $1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "input.txt"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	const output = "/help\n@image:missing.png\n中文 @input.txt"
	req := SendRequest{Text: "/inspect @input.txt", Terminal: []compose.TerminalBlock{{Source: "终端 1", Text: output}}}
	if err := m.Send(ctx, sid, SendRequest{Text: "@missing"}); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := m.Send(ctx, sid, req); err != nil {
		t.Fatal(err)
	}
	var text string
	select {
	case text = <-received:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if !strings.HasPrefix(text, "inspect @input.txt") || strings.Count(text, "<referenced-files>") != 1 || strings.Contains(text, "private") {
		t.Fatalf("wrong outbound content %q", text)
	}
	for _, enqueue := range []func(context.Context, string, SendRequest) error{m.Steer, m.FollowUp} {
		if err := enqueue(ctx, sid, req); err != nil {
			t.Fatal(err)
		}
	}
	queued, err := m.Snapshot(sid)
	if err != nil {
		t.Fatal(err)
	}
	if queued.Title != req.Text {
		t.Fatalf("exposed expanded prompt in title: %q", queued.Title)
	}
	if len(queued.Timeline.Items) != 3 {
		t.Fatalf("unexpected timeline: %+v", queued.Timeline.Items)
	}
	for _, item := range queued.Timeline.Items {
		if item.User == nil || item.User.Text != text || item.User.ReferenceHint == "" {
			t.Fatalf("live text mismatch: %+v", item)
		}
	}
	close(release)
	waitIdle(t, m, sid)
	reopened, err := m.ReloadSession(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.Timeline.Items) != 1 || reopened.Timeline.Items[0].User.Text != text {
		t.Fatal("replayed text mismatch")
	}
	user := reopened.Timeline.Items[0].User
	history := SendRequest{Text: user.Text, ReferenceHint: user.ReferenceHint, TerminalParts: user.TerminalParts}
	if draft := history.EditableText(); draft != "inspect @input.txt" {
		t.Fatalf("reopened editor: %q", draft)
	}
	target := reopened.Timeline.Items[0].EntryID
	if err := m.EditFromEntry(ctx, sid, target, SendRequest{Text: "@missing"}, false); err == nil {
		t.Fatal("invalid edit accepted")
	}
	if err := m.EditFromEntry(ctx, sid, target, SendRequest{Text: "edited", Terminal: history.EditableTerminal()}, false); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if got != "edited\n\n[终端 1 · 终端输出]\n"+output {
			t.Fatalf("re-expanded edit %q", got)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitIdle(t, m, sid)
}

// Pause at the SDK boundary, after resolving and reserving an enqueue.
type pausedQueue struct {
	*fakeSession
	entered, release chan struct{}
}

func (f *pausedQueue) SteerContent(ctx context.Context, _ []agent.ContentPart) error {
	close(f.entered)
	select {
	case <-f.release:
		return agent.ErrSessionIdle
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (f *pausedQueue) FollowUpContent(ctx context.Context, p []agent.ContentPart) error {
	return f.SteerContent(ctx, p)
}

func TestEnqueueCannotCrossRunBoundary(t *testing.T) {
	for _, kind := range []string{"steer", "follow-up"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			stopA := make(chan struct{})
			m := newTestManager(t, session.NewMemoryStore(), trust.NewMemoryManager(), time.Now, nil)
			newHandle := m.newHandleFunc
			gate := &pausedQueue{entered: make(chan struct{}), release: make(chan struct{})}
			m.newHandleFunc = func(opts ...agent.Option) (sessionHandle, error) {
				h, err := newHandle(opts...)
				if err != nil {
					return nil, err
				}
				gate.fakeSession = h.(*fakeSession)
				gate.streamHook = func(ctx context.Context, f *fakeSession, parts []agent.ContentPart) (string, error) {
					if parts[0].Text == "A" {
						select {
						case <-stopA:
						case <-ctx.Done():
							return "", ctx.Err()
						}
					}
					f.emit(agent.AgentSettledEvent{Reason: "completed"})
					return "", nil
				}
				return gate, nil
			}
			snap, err := m.CreateSession(ctx, CreateOptions{Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			sid := snap.SessionID
			if err := m.Send(ctx, sid, SendRequest{Text: "A"}); err != nil {
				t.Fatal(err)
			}
			queue := m.Steer
			if kind == "follow-up" {
				queue = m.FollowUp
			}
			result := make(chan error, 1)
			go func() { result <- queue(ctx, sid, SendRequest{Text: "only for A"}) }()
			select {
			case <-gate.entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			close(stopA)
			ms := m.getSession(sid)
			for {
				ms.mu.Lock()
				waiting := ms.enqueueDrained != nil
				ms.mu.Unlock()
				if waiting {
					break
				}
				if ctx.Err() != nil {
					t.Fatal("settlement did not wait for SDK call")
				}
				time.Sleep(time.Millisecond)
			}
			if err := m.Send(ctx, sid, SendRequest{Text: "B"}); !errors.Is(err, agent.ErrSessionBusy) {
				t.Fatalf("new run admitted: %v", err)
			}
			close(gate.release)
			if err := <-result; !errors.Is(err, agent.ErrSessionIdle) {
				t.Fatalf("late enqueue: %v", err)
			}
			waitIdle(t, m, sid)
			if err := m.Send(ctx, sid, SendRequest{Text: "B"}); err != nil {
				t.Fatal(err)
			}
			waitIdle(t, m, sid)
			after, err := m.Snapshot(sid)
			if err != nil {
				t.Fatal(err)
			}
			if len(after.Timeline.Items) != 2 || after.Timeline.Items[1].User.Text != "B" {
				t.Fatalf("stale queue row: %+v", after.Timeline.Items)
			}
		})
	}
}

type swappingExtension struct{ template string }

func (x swappingExtension) ListExtensions(cwd string) (settings.ExtensionsSnapshot, error) {
	if e := os.Rename(cwd, cwd+".old"); e != nil {
		return settings.ExtensionsSnapshot{}, e
	}
	if e := os.Mkdir(cwd, 0700); e != nil {
		return settings.ExtensionsSnapshot{}, e
	}
	return settings.ExtensionsSnapshot{Templates: []config.TemplateSummary{{Name: "inspect", Path: x.template}}}, nil
}

func TestWorktreeReplacedDuringPreparation(t *testing.T) {
	m := newTestManager(t, session.NewMemoryStore(), trust.NewMemoryManager(), time.Now, func(s *fakeSession) {
		s.streamHook = func(context.Context, *fakeSession, []agent.ContentPart) (string, error) {
			t.Error("unexpected SDK stream")
			return "", nil
		}
	})
	snap, e := m.CreateSession(t.Context(), CreateOptions{Cwd: t.TempDir(), Model: "gpt-5"})
	if e != nil {
		t.Fatal(e)
	}
	if e = exec.Command("git", "init", "-q", snap.Cwd).Run(); e != nil {
		t.Fatal(e)
	}
	root, e := workspace.Open(snap.Cwd)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	list, e := gitx.Worktrees(t.Context(), root)
	if e != nil {
		t.Fatal(e)
	}
	template := filepath.Join(t.TempDir(), "inspect.md")
	if e = os.WriteFile(template, []byte("hello"), 0600); e != nil {
		t.Fatal(e)
	}
	m.extensions = swappingExtension{template}
	ctx := WithTreeTarget(t.Context(), &gitx.TreeTarget{List: list, Tree: list.Trees[0]})
	e = m.Send(ctx, snap.SessionID, SendRequest{Text: "/inspect"})
	if !errors.Is(e, gitx.ErrStale) {
		t.Fatal(e)
	}
	if _, e = os.Stat(snap.Cwd + ".old"); e != nil {
		t.Fatal(e)
	}
}

func TestRejectBeforePublishingSend(t *testing.T) {
	store := session.NewMemoryStore()
	m := newTestManager(t, store, trust.NewMemoryManager(), time.Now, func(s *fakeSession) {
		s.streamHook = func(context.Context, *fakeSession, []agent.ContentPart) (string, error) {
			t.Error("unexpected SDK stream")
			return "", nil
		}
	})
	snap, e := m.CreateSession(t.Context(), CreateOptions{Cwd: t.TempDir(), Model: "gpt-5"})
	if e != nil {
		t.Fatal(e)
	}
	ms := m.getSession(snap.SessionID)
	ms.mu.Lock()
	ms.runInFlight = true
	ms.mu.Unlock()
	if e = exec.Command("git", "init", "-q", snap.Cwd).Run(); e != nil {
		t.Fatal(e)
	}
	root, e := workspace.Open(snap.Cwd)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	list, e := gitx.Worktrees(t.Context(), root)
	if e != nil {
		t.Fatal(e)
	}
	target := gitx.TreeTarget{List: list, Tree: list.Trees[0]}
	consume, e := target.Handoff(t.Context(), target.Tree.Path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(snap.Cwd, snap.Cwd+".old"); e != nil {
		t.Fatal(e)
	}
	if e = os.Mkdir(snap.Cwd, 0700); e != nil {
		t.Fatal(e)
	}
	e = m.startPrepared(ms, ms.handle(), preparedSend{consume: consume, request: SendRequest{Text: "ghost"}, title: "ghost"})
	if !errors.Is(e, gitx.ErrStale) {
		t.Fatal(e)
	}
	live, e := m.Snapshot(snap.SessionID)
	if e != nil {
		t.Fatal(e)
	}
	tr, e := store.Get(snap.SessionID)
	if e != nil {
		t.Fatal(e)
	}
	if live.Title != "" || live.Status.State != StateIdle || len(live.Timeline.Items) != 0 || live.Seq != snap.Seq || ms.hasSentMsg || ms.runInFlight || tr.Header.Title != "" {
		t.Fatal(live)
	}
}
