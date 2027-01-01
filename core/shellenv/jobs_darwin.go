package shellenv

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// MyGo starts a new session for each PTY but doesn't export the PID. Require
// the direct child to identify itself before it can start any user code.
// The shell execs in place so job control remains with the login shell.
type Jobs struct {
	dir   string
	sid   int
	start unix.Timeval
}

func (j *Jobs) Wrap(cmd []string) ([]string, error) {
	dir, err := os.MkdirTemp("", "sparrow-pty-")
	if err != nil {
		return nil, err
	}
	j.dir = dir
	const script = `printf '%s\n' "$$" > "$1/pid" || exit 126
tries=0
while [ ! -f "$1/ready" ]; do
  tries=$((tries + 1))
  [ "$tries" -le 250 ] || exit 126
  [ -d "$1" ] && /bin/sleep 0.02 || exit 126
done
shift
exec "$@"`
	return append([]string{"/bin/sh", "-c", script, "sparrow-pty", dir}, cmd...), nil
}

// Wait runs on the terminal worker. Cancellation before the handshake never
// authorizes a login. The native process can still be waiting for a view.
func (j *Jobs) Wait(cancel, done <-chan struct{}) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-cancel:
			return
		case <-done:
			return
		case <-ticker.C:
			b, err := os.ReadFile(j.dir + "/pid")
			if err != nil || !strings.HasSuffix(string(b), "\n") {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil || pid <= 1 {
				return
			}
			k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
			if err != nil || int(k.Eproc.Ppid) != os.Getpid() {
				return
			}
			sid, err := unix.Getsid(pid)
			if err != nil || sid != pid {
				return
			}
			j.sid, j.start = sid, k.Proc.P_starttime
			if err := os.WriteFile(j.dir+"/ready", nil, 0600); err != nil {
				_ = os.RemoveAll(j.dir)
			}
			return
		}
	}
}

// Cleanup runs after the leader has been reaped. Jobs in other process
// groups can ignore HUP. A detached session is outside our ownership.
func (j *Jobs) Cleanup() {
	if j.dir != "" {
		_ = os.RemoveAll(j.dir)
	}
	if j.sid == 0 {
		return
	}
	j.reap(processTable{
		list:   func() ([]unix.KinfoProc, error) { return unix.SysctlKinfoProcSlice("kern.proc.all") },
		sid:    unix.Getsid,
		lookup: func(pid int) (*unix.KinfoProc, error) { return unix.SysctlKinfoProc("kern.proc.pid", pid) },
		signal: unix.Kill,
	})
}

type processTable struct {
	list   func() ([]unix.KinfoProc, error)
	sid    func(int) (int, error)
	lookup func(int) (*unix.KinfoProc, error)
	signal func(int, unix.Signal) error
}

func (j *Jobs) reap(table processTable) {
	for pass := 0; ; pass++ {
		sig := unix.SIGTERM
		if pass >= 5 {
			sig = unix.SIGKILL
		}
		if j.sweep(table, sig) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (j *Jobs) sweep(table processTable, sig unix.Signal) bool {
	all, err := table.list()
	if err != nil {
		return false
	}
	for _, k := range all {
		if int(k.Proc.P_pid) == j.sid && k.Proc.P_starttime != j.start {
			return true
		} // recycled leader ID
	}
	// Reading the SID is not atomic with enumeration. A disappearing
	// parent may have forked a child just outside the first snapshot.
	seen := make(map[int32]unix.Timeval, len(all))
	empty := true
	for _, k := range all {
		pid := int(k.Proc.P_pid)
		if pid <= 1 || k.Proc.P_stat == 5 {
			continue
		} // zombies have released their files
		sid, err := table.sid(pid)
		if err != nil {
			empty = false
			continue
		}
		seen[k.Proc.P_pid] = k.Proc.P_starttime
		if sid != j.sid {
			continue
		}
		empty = false
		// Check both birth time and session again just before signalling.
		live, err := table.lookup(pid)
		if err != nil || live.Proc.P_starttime != k.Proc.P_starttime {
			continue
		}
		if sid, err = table.sid(pid); err == nil && sid == j.sid {
			_ = table.signal(pid, sig)
		}
	}
	if !empty {
		return false
	}
	// Require every live process at the second snapshot to have a known
	// non-matching SID and the same birth time. New and recycled PIDs
	// require another pass, including a child whose parent left the SID.
	after, err := table.list()
	if err != nil {
		return false
	}
	for _, k := range after {
		if k.Proc.P_pid <= 1 || k.Proc.P_stat == 5 {
			continue
		}
		if start, ok := seen[k.Proc.P_pid]; !ok || start != k.Proc.P_starttime {
			return false
		}
	}
	return true
}
