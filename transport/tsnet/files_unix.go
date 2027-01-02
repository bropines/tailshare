//go:build unix

// SPDX-License-Identifier: BSD-3-Clause
package tsnet

import (
	"os"

	"golang.org/x/sys/unix"
)

func exclusive(f *os.File) bool { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil }
func openRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
}
