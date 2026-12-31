package gitx

import (
	"fmt"

	"golang.org/x/sys/unix"
)

type moves struct {
	fd   int
	dirs []int
}

func newMoves() (*moves, error) {
	fd, e := unix.Kqueue()
	if e != nil {
		return nil, e
	}
	unix.CloseOnExec(fd)
	return &moves{fd: fd}, nil
}
func (m *moves) watch(path string) error {
	fd, e := unix.Open(path, unix.O_EVTONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if e != nil {
		return e
	}
	m.dirs = append(m.dirs, fd)
	var ev unix.Kevent_t
	unix.SetKevent(&ev, fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
	ev.Fflags = unix.NOTE_RENAME | unix.NOTE_DELETE | unix.NOTE_REVOKE
	_, e = unix.Kevent(m.fd, []unix.Kevent_t{ev}, nil, nil)
	return e
}
func (m *moves) changed() bool {
	n, e := unix.Kevent(m.fd, nil, make([]unix.Kevent_t, 1), &unix.Timespec{})
	return n != 0 || e != nil
}
func (m *moves) close() {
	unix.Close(m.fd)
	for _, fd := range m.dirs {
		unix.Close(fd)
	}
}

func birth(path string) string {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || st.Btim.Sec == 0 {
		return ""
	}
	return fmt.Sprint(st.Btim)
}
