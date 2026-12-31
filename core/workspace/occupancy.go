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
