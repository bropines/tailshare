//go:build linux || darwin

package main

import (
	"golang.org/x/sys/unix"
	"os"
	"syscall"
)

func openKey(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
func privateKey(st os.FileInfo) bool {
	return st.Mode().Perm()&0077 == 0 && int(st.Sys().(*syscall.Stat_t).Uid) == os.Geteuid()
}
