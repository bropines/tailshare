//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"os"
	"syscall"

	ts "github.com/bropines/tailshare"
)

func claimDirectory(dir string) (*os.File, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		if err == syscall.EWOULDBLOCK {
			return nil, ts.ErrBusy
		}
		return nil, err
	}
	return os.NewFile(uintptr(fd), dir), nil
}
