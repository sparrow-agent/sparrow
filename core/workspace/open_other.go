//go:build !unix

package workspace

import "os"

func openChild(*os.File, string, bool) (*os.File, error)     { return nil, os.ErrInvalid }
func childInfo(*os.File, string) (os.FileMode, int64, error) { return 0, 0, os.ErrInvalid }
