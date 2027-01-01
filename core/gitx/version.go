package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Git may resolve its absolute paths again after chdir. Reject the entire
// observation on metadata churn, including rename-away-and-back (ctime).
type version map[string]string

func stamp(p string) (string, error) {
	var st unix.Stat_t
	if e := unix.Lstat(p, &st); e != nil {
		if errors.Is(e, os.ErrNotExist) {
			return "missing", nil
		}
		return "", e
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return "", ErrRestricted
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d", st.Dev, st.Ino, st.Ctim.Sec, st.Ctim.Nsec, st.Size), nil
}
func (v version) add(paths ...string) error {
	for _, p := range paths {
		if _, ok := v[p]; ok {
			continue
		}
		id, e := stamp(p)
		if e != nil {
			return e
		}
		v[p] = id
	}
	return nil
}
func (v version) check() error {
	for p, id := range v {
		now, e := stamp(p)
		if e != nil || now != id {
			return ErrStale
		}
	}
	return nil
}
func (v version) track(repo Repository) error {
	if e := v.add(repo.paths()...); e != nil {
		return e
	}
	return v.add(filepath.Join(repo.GitDir, "index"), filepath.Join(repo.GitDir, "HEAD"), filepath.Join(repo.CommonDir, "config"), filepath.Join(repo.CommonDir, "info"), filepath.Join(repo.CommonDir, "info/exclude"), filepath.Join(repo.CommonDir, "info/attributes"))
}

// Copy data files into a private snapshot. Never open a FIFO for blocking IO.
func copyData(src, dst string, limit int64) error {
	fd, e := unix.Open(src, unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	f := os.NewFile(uintptr(fd), src)
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		return ErrRestricted
	}
	if st.Size() > limit {
		return ErrLimit
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil {
		return e
	}
	if int64(len(data)) != st.Size() {
		return ErrStale
	}
	if e = os.WriteFile(dst, data, 0600); e != nil {
		return e
	}
	return os.Chtimes(dst, st.ModTime(), st.ModTime())
}
func prepare(ctx context.Context, tmp, dir string, repo Repository, execGit command) ([]string, error) {
	if e := copyData(filepath.Join(repo.GitDir, "index"), filepath.Join(tmp, "index"), 64<<20); e != nil {
		return nil, e
	}
	if e := os.Mkdir(filepath.Join(tmp, "info"), 0700); e != nil {
		return nil, e
	}
	for _, name := range []string{"info/exclude", "info/attributes"} {
		if e := copyData(filepath.Join(repo.CommonDir, name), filepath.Join(tmp, name), 1<<20); e != nil {
			return nil, e
		}
	}
	raw, e := execGit(ctx, dir, "config", "--null", "--list")
	if e != nil {
		return nil, e
	}
	var env []string
	for rec := range strings.SplitSeq(raw, "\x00") {
		k, val, ok := strings.Cut(rec, "\n")
		k = strings.ToLower(k)
		val = strings.ToLower(val)
		switch k {
		case "core.filemode", "core.ignorecase", "core.symlinks", "core.precomposeunicode", "core.autocrlf", "core.eol":
			if !ok {
				val = "true"
			}
			switch val {
			case "true", "false", "yes", "no", "on", "off", "0", "1", "input", "lf", "crlf", "native":
			default:
				return nil, ErrRestricted
			}
			i := len(env) / 2
			env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, k), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, val))
		case "core.attributesfile", "core.excludesfile", "core.sparsecheckout", "extensions.worktreeconfig":
			return nil, ErrRestricted
		}
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(env)/2)), nil
}

// Git reopens absolute paths. Observe ancestor moves for the whole query
// and discard results, even if paths were restored. This detects changes,
// not descriptor-relative I/O or exclusion of concurrent filesystem writes.
type observation struct {
	*moves
	seen map[string]bool
}

func observe(p string) (*observation, error) {
	m, e := newMoves()
	if e != nil {
		return nil, ErrRestricted
	}
	o := &observation{m, map[string]bool{}}
	if e = o.add(p); e != nil {
		m.close()
		return nil, e
	}
	return o, nil
}
func (o *observation) add(paths ...string) error {
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return ErrRestricted
		}
		if o.seen[p] {
			continue
		}
		if parent := filepath.Dir(p); parent != p {
			if e := o.add(parent); e != nil {
				return e
			}
		}
		if e := o.watch(p); e != nil {
			return ErrRestricted
		}
		o.seen[p] = true
	}
	return nil
}

// WatchDirectory observes renames of a directory or any ancestor while
// admission waits for locks. Revalidate the pinned root after registration,
// then sample unchanged exactly once at admission. Always call release.
func WatchDirectory(path string) (unchanged func() bool, release func(), err error) {
	o, err := observe(path)
	if err != nil {
		return nil, nil, err
	}
	return func() bool { return !o.changed() }, o.close, nil
}
