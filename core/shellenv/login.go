package shellenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LoginCommand uses the environment already installed by Apply at startup.
// Never resolve an executable relative to the session directory.
func LoginCommand() ([]string, error) {
	shell := resolveShell("", os.LookupEnv)
	if !filepath.IsAbs(shell) {
		return nil, errors.New("登录 Shell 必须使用绝对路径")
	}
	info, err := os.Stat(shell)
	if err != nil {
		return nil, fmt.Errorf("无法访问登录 Shell: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, fmt.Errorf("登录 Shell 不可执行: %s", shell)
	}
	return []string{shell, "-l"}, nil
}
