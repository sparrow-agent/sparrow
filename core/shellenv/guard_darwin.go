package shellenv

import (
	"fmt"
	"os"
	"syscall"
)

// GuardLogin verifies the PTY's actual cwd after chdir, before running any
// login scripts. Keep the original directory open until the child exits to
// prevent inode reuse. All variable data is passed as arguments, never code.
func GuardLogin(dir os.FileInfo, source string, command []string) ([]string, error) {
	st, ok := dir.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("无法核实终端目录身份")
	}
	const guard = `[ "." -ef "$1" ] && [ "$(/usr/bin/stat -f '%d:%i' .)" = "$2" ] || exit 125
shift 2
exec "$@"`
	return append([]string{"/bin/sh", "-c", guard, "sparrow-terminal", source, fmt.Sprintf("%d:%d", st.Dev, st.Ino)}, command...), nil
}
