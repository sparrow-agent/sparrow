// Package terminal owns native terminal lifetimes independently of view mounts.
package terminal

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	native "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/core/shellenv"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type Phase int

const (
	Idle Phase = iota
	Starting
	Running
	Closing
	Closed
	Exited
	Failed
)

type State struct {
	Phase    Phase
	Terminal *native.Terminal
	ExitCode int
	Err      error
}

type process interface {
	Close() error
	Done() <-chan struct{}
	ExitCode() int
}

type loader struct {
	mu      sync.Mutex
	pending *lookup
	path    func() (string, error)
}
type lookup struct {
	done chan struct{}
	err  error
}

// LibraryPath may download a library. Share only in-flight attempts so that
// failure remains retryable and a canceled tab can leave immediately.
func (l *loader) wait(ctx context.Context) error {
	l.mu.Lock()
	call := l.pending
	if call == nil {
		call = &lookup{done: make(chan struct{})}
		l.pending = call
		go func() {
			_, call.err = l.path()
			l.mu.Lock()
			l.pending = nil
			close(call.done)
			l.mu.Unlock()
		}()
	}
	l.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-call.done:
		return call.err
	}
}

var errRestart = errors.New("终端库加载失败，请修复后重启应用")

var library = loader{path: func() (string, error) {
	path, err := native.LibraryPath()
	if err != nil {
		return "", err
	}
	if err := native.Load(); err != nil {
		return "", fmt.Errorf("%w: %w", errRestart, err)
	}
	return path, nil
}}

// Tab belongs to one window and one session. Start and Close are UI-thread
// operations. The window owner must Close even hidden tabs on disposal.
type Tab struct {
	State      *ui.Signal[State]
	OnToggle   func()
	OnAdd      func()
	Selected   *ui.Signal[bool]
	post       func(func())
	session    string
	current    *attempt
	load       *loader
	spawn      func(native.Options) (process, error)
	checkpoint time.Duration
}

type attempt struct {
	context.Context
	cancel context.CancelFunc
	done   chan struct{}
	jobs   shellenv.Jobs
}

func NewTab(c *ui.Context, session string) *Tab {
	return &Tab{Selected: ui.NewSignal(false), State: ui.NewSignal(State{}),
		post:       c.Post,
		session:    session,
		load:       &library,
		spawn:      func(opts native.Options) (process, error) { return native.New(opts) },
		checkpoint: 3 * time.Second,
	}
}

// Start also handles retry. A fresh target is required on every attempt.
func (t *Tab) Start(target workspace.TerminalTarget) bool {
	if t.current != nil {
		return false
	}
	if target.SessionID == "" || target.SessionID != t.session {
		t.State.Set(State{Phase: Failed, Err: errors.New("请从原会话启动终端")})
		return false
	}
	release, err := workspace.AdmitTerminal(t.session)
	if err != nil {
		t.State.Set(State{Phase: Failed, Err: err})
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &attempt{Context: ctx, cancel: cancel, done: make(chan struct{})}
	t.Selected.Set(false)
	t.current = a
	t.State.Set(State{Phase: Starting})
	go t.run(a, target, release)
	return true
}

// Close detaches input immediately. The returned channel is independent of
// window posts and closes only after the worker has finished cleanup.
func (t *Tab) Close() <-chan struct{} {
	a := t.current
	if a == nil {
		t.State.Set(State{Phase: Closed})
		done := make(chan struct{})
		close(done)
		return done
	}
	if a.Err() == nil {
		a.cancel()
		go t.watchClose(a)
		t.State.Set(State{Phase: Closing})
	}
	return a.done
}

func (t *Tab) run(a *attempt, target workspace.TerminalTarget, release func()) {
	var final State
	defer func() {
		release()
		close(a.done)
		t.post(func() {
			if t.current != a {
				return
			}
			t.current = nil
			if a.Err() != nil {
				final.Phase = Closed
			}
			a.cancel()
			t.State.Set(final)
		})
	}()
	root, err := target.Open()
	if err != nil {
		final = State{Phase: Failed, Err: err}
		return
	}
	defer root.Close()
	defer a.jobs.Cleanup()
	p, err := t.open(a, target, root)
	if err != nil {
		final = State{Phase: Failed, Err: err}
		return
	}
	t.post(func() {
		if t.current == a && a.Err() == nil {
			term, _ := p.(*native.Terminal)
			t.State.Set(State{Phase: Running, Terminal: term})
		}
	})
	a.jobs.Wait(a.Done(), p.Done())
	select {
	case <-a.Done():
	case <-p.Done():
	}
	err = p.Close()
	<-p.Done()
	final = State{Phase: Exited, ExitCode: p.ExitCode(), Err: err}
	if final.ExitCode < 0 && a.Err() == nil {
		final = State{Phase: Failed, Err: errors.New("Shell 启动失败，请检查目录和登录 Shell 后重试")}
	}
}

func (t *Tab) open(ctx *attempt, target workspace.TerminalTarget, root *workspace.Root) (process, error) {
	if err := t.load.wait(ctx); err != nil {
		return nil, fmt.Errorf("无法加载终端库: %w", err)
	}
	release, err := workspace.Admit()
	if err != nil {
		return nil, err
	}
	defer release()
	if err := root.Validate(); err != nil {
		return nil, err
	}
	cmd, err := shellenv.LoginCommand()
	if err != nil {
		return nil, err
	}
	cmd, err = shellenv.GuardLogin(root.Identity().Info(), target.Dir, cmd)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd, err = ctx.jobs.Wrap(cmd)
	if err != nil {
		return nil, err
	}
	return t.spawn(native.Options{Dir: root.Identity().Path, Command: cmd,
		OnSelectionChange: func(sel native.SelectionState) {
			t.post(func() {
				if t.current == ctx && ctx.Err() == nil {
					t.Selected.Set(sel.Selected)
				}
			})
		},
		ContextMenu: func(m *ui.Menu) {
			if t.current != ctx || t.OnAdd == nil {
				return
			}
			term := t.State.Peek().Terminal
			m.Item("添加到对话").Disabled(term == nil || !term.Selection().Selected).OnClick(func() {
				if t.current == ctx {
					t.OnAdd()
				}
			})
		},
		// Keep the application search shortcut even when the shell has focus.
		Keybinds: []native.Keybind{{Mods: ui.Cmd, Key: ui.KeyK, Action: native.ActionNone}},
		OnKey: func(mods ui.Modifiers, key ui.Key) bool {
			if mods == ui.Ctrl && key == ui.KeyBackquote && t.OnToggle != nil {
				t.OnToggle()
				return true
			}
			return false
		}})
}

func (t *Tab) watchClose(a *attempt) {
	select {
	case <-a.done:
		return
	case <-time.After(t.checkpoint):
		t.post(func() {
			if t.current == a {
				t.State.Set(State{Phase: Closing, Err: errors.New("终端清理尚未完成，正在等待 Shell 和前后台任务退出")})
			}
		})
	}
}

// Dispose cancels a window-owned attempt without writing signals during unmount.
func (t *Tab) Dispose() {
	if t.current != nil {
		t.current.cancel()
	}
}

// Active also covers startup and cleanup. A native close continuation can
// run before the final UI post; in that case the attempt is already done.
func (t *Tab) Active() bool {
	if t.current == nil {
		return false
	}
	select {
	case <-t.current.done:
		return false
	default:
		return true
	}
}
