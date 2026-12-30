//go:build unix

package compose

import "syscall"

// A FIFO can replace a path between validation and open. The descriptor
// must be acquired without waiting for a writer before we can inspect it.
const openFlags = syscall.O_NONBLOCK | syscall.O_NOCTTY
