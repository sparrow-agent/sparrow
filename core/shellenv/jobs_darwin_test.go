package shellenv

import (
	"testing"
	"time"

	"github.com/sparrow-agent/sparrow/core/workspace"
	"golang.org/x/sys/unix"
)

func TestReapForkDuringEnumeration(t *testing.T) {
	release, err := workspace.AdmitTerminal("test-fork")
	if err != nil {
		t.Fatal(err)
	}
	var parent, child unix.KinfoProc
	parent.Proc.P_pid = 42
	child.Proc.P_pid = 43
	current := []unix.KinfoProc{parent}
	signalled := make(chan int, 1)
	allowExit := make(chan struct{})
	table := processTable{
		list: func() ([]unix.KinfoProc, error) { return current, nil },
		sid: func(pid int) (int, error) {
			if pid == 42 {
				current = []unix.KinfoProc{child}
				return 0, unix.ESRCH
			}
			return 41, nil
		},
		lookup: func(int) (*unix.KinfoProc, error) { return &child, nil },
		signal: func(pid int, _ unix.Signal) error {
			signalled <- pid
			<-allowExit
			current = nil
			return nil
		},
	}
	done := make(chan struct{})
	go func() { defer close(done); defer release(); j := Jobs{sid: 41}; j.reap(table) }()
	select {
	case <-done:
		t.Fatal("released on incomplete snapshot")
	case pid := <-signalled:
		if pid != 43 {
			t.Error(pid)
		}
	case <-time.After(time.Second):
		t.Fatal("child missed")
	}
	if leave, err := workspace.ReserveRemoval(); err == nil {
		leave()
		t.Error("released before child exit")
	}
	close(allowExit)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cleanup stuck")
	}
}
