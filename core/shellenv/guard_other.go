//go:build !darwin

package shellenv

import (
	"errors"
	"os"
)

func GuardLogin(os.FileInfo, string, []string) ([]string, error) {
	return nil, errors.New("当前平台尚不支持终端目录核验")
}

type Jobs struct{}

func (*Jobs) Wrap(cmd []string) ([]string, error) { return cmd, nil }
func (*Jobs) Wait(cancel, done <-chan struct{})   {}
func (*Jobs) Cleanup()                            {}
