//go:build !unix

package workspace

import "os"

func openChild(*os.File, string, bool) (*os.File, error) { return nil, os.ErrInvalid }
