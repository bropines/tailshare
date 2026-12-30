//go:build unix

package daemon

import "syscall"

// A final component replaced by a FIFO must not stall scheduler shutdown.
const syncReadFlags = syscall.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW
