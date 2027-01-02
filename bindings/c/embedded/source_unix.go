//go:build unix

// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"os"
	"syscall"
)

// A file replaced by a FIFO must not stall shutdown.
func openSource(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
