package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// A short exclusive section covers the final occupancy snapshot through Git
// removal. Admission never waits behind removal, including on the UI thread.
var directoryGate sync.RWMutex
var ErrRemoving = errors.New("工作树正在移除或有目录操作进行中，请稍后重试")

func Admit() (func(), error) {
	if !directoryGate.TryRLock() {
		return nil, ErrRemoving
	}
	return directoryGate.RUnlock, nil
}
func ReserveRemoval() (func(), error) {
	if !directoryGate.TryLock() {
		return nil, ErrRemoving
	}
	// A shell can cd anywhere. Exclude new attempts until Git finishes.
	if HasActiveTerminals() {
		directoryGate.Unlock()
		return nil, ErrActiveTerminal
	}
	return directoryGate.Unlock, nil
}

type Use struct{ Path, Reason string }

// CheckUses runs on a worker. Also walk actual ancestors to catch aliases on
// case-insensitive filesystems. Unknown occupancy fails closed.
func CheckUses(target string, uses []Use) error {
	root, e := os.Stat(target)
	if e != nil {
		return e
	}
	for _, u := range uses {
		if !filepath.IsAbs(u.Path) {
			return fmt.Errorf("无法核实占用目录，%s", u.Reason)
		}
		p, e := filepath.EvalSymlinks(u.Path)
		if e != nil {
			return fmt.Errorf("无法核实 %s 的目录 %q，请关闭后重试", u.Reason, u.Path)
		}
		for {
			info, e := os.Stat(p)
			if e != nil {
				return e
			}
			if os.SameFile(info, root) {
				return fmt.Errorf("%s 占用 %s，请切离或结束任务后重试", u.Reason, u.Path)
			}
			if p == filepath.Dir(p) {
				break
			}
			p = filepath.Dir(p)
		}
	}
	return nil
}

// Terminal attempts outlive their windows. Keep only counts and session IDs,
// never UI references. A successful delete leaves a tombstone for stale UI
// snapshots in other windows until process exit (session IDs are unique).
var terminalGate = struct {
	sync.Mutex
	active   map[string]int
	deleting map[string]bool
}{active: make(map[string]int), deleting: make(map[string]bool)}

var ErrActiveTerminal = errors.New("请先关闭活动终端并等待清理完成")

// AdmitTerminal registers synchronously before starting the worker. Release
// only once the PTY is gone, even when the originating window was destroyed.
func AdmitTerminal(id string) (func(), error) {
	leave, err := Admit()
	if err != nil {
		return nil, err
	}
	defer leave()
	terminalGate.Lock()
	defer terminalGate.Unlock()
	if terminalGate.deleting[id] {
		return nil, errors.New("会话正在删除或已删除")
	}
	terminalGate.active[id]++
	return sync.OnceFunc(func() {
		terminalGate.Lock()
		defer terminalGate.Unlock()
		terminalGate.active[id]--
		if terminalGate.active[id] == 0 {
			delete(terminalGate.active, id)
		}
	}), nil
}

// ReserveSessionDeletion precedes launching the asynchronous delete. Never
// wait for a Shell on the UI thread; the user can close it and retry.
func ReserveSessionDeletion(id string) (finish func(success bool), err error) {
	terminalGate.Lock()
	defer terminalGate.Unlock()
	if terminalGate.active[id] > 0 {
		return nil, ErrActiveTerminal
	}
	if terminalGate.deleting[id] {
		return nil, errors.New("会话正在删除或已删除")
	}
	terminalGate.deleting[id] = true
	return func(success bool) {
		if !success {
			terminalGate.Lock()
			delete(terminalGate.deleting, id)
			terminalGate.Unlock()
		}
	}, nil
}

func HasActiveTerminals() bool {
	terminalGate.Lock()
	defer terminalGate.Unlock()
	return len(terminalGate.active) > 0
}
