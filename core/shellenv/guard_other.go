//go:build !darwin

package shellenv

import (
	"errors"
	"os"
)

func GuardLogin(os.FileInfo, string, []string) ([]string, error) {
	return nil, errors.New("当前平台尚不支持终端目录核验")
}
