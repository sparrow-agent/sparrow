package gitx

import (
	"fmt"

	"golang.org/x/sys/unix"
)

type moves struct{ fd int }

func newMoves() (*moves, error) {
	fd, e := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	return &moves{fd}, e
}
func (m *moves) watch(path string) error {
	_, e := unix.InotifyAddWatch(m.fd, path, unix.IN_MOVE_SELF|unix.IN_DELETE_SELF|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
	return e
}
func (m *moves) changed() bool { _, e := unix.Read(m.fd, make([]byte, 4096)); return e != unix.EAGAIN }
func (m *moves) close()        { unix.Close(m.fd) }

func birth(path string) string {
	var st unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &st) != nil || st.Mask&unix.STATX_BTIME == 0 {
		return ""
	}
	return fmt.Sprint(st.Btime.Sec, ":", st.Btime.Nsec)
}
