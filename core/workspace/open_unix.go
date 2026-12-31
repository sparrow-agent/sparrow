//go:build unix

package workspace

import (
	"golang.org/x/sys/unix"
	"os"
)

// Open one component relative to the pinned parent, including the final file.
// O_NONBLOCK prevents a concurrent FIFO replacement waiting for a writer.
func openChild(parent *os.File, name string, dir bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY
	if dir {
		flags |= unix.O_DIRECTORY
	}
	raw, e := parent.SyscallConn()
	if e != nil {
		return nil, e
	}
	var fd int
	var err error
	if e = raw.Control(func(p uintptr) {
		var st unix.Stat_t
		err = unix.Fstatat(int(p), name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err != nil {
			return
		}
		want := uint32(unix.S_IFREG)
		if dir {
			want = unix.S_IFDIR
		}
		if uint32(st.Mode)&unix.S_IFMT != want {
			err = ErrType
			return
		}
		fd, err = unix.Openat(int(p), name, flags, 0)
	}); e != nil {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	st, e := f.Stat()
	if e != nil {
		f.Close()
		return nil, e
	}
	if dir && !st.IsDir() || !dir && !st.Mode().IsRegular() {
		f.Close()
		return nil, ErrType
	}
	return f, nil
}

func childInfo(f *os.File, name string) (os.FileMode, int64, error) {
	raw, e := f.SyscallConn()
	if e != nil {
		return 0, 0, e
	}
	var st unix.Stat_t
	var err error
	if e = raw.Control(func(fd uintptr) { err = unix.Fstatat(int(fd), name, &st, unix.AT_SYMLINK_NOFOLLOW) }); e != nil {
		return 0, 0, e
	}
	if err != nil {
		return 0, 0, err
	}
	mode := os.FileMode(st.Mode & 0777)
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		mode |= os.ModeDir
	case unix.S_IFLNK:
		mode |= os.ModeSymlink
	case unix.S_IFREG:
	case unix.S_IFIFO:
		mode |= os.ModeNamedPipe
	case unix.S_IFSOCK:
		mode |= os.ModeSocket
	case unix.S_IFCHR:
		mode |= os.ModeDevice | os.ModeCharDevice
	default:
		mode |= os.ModeDevice
	}
	return mode, st.Size, nil
}
