package core

import (
	"os"
	"runtime"
	"syscall"
)

func sparseZero(f *os.File, off, end int64) bool {
	if end <= off {
		return true
	}
	const keepSize, punchHole = 0x01, 0x02
	err := syscall.Fallocate(int(f.Fd()), keepSize|punchHole, off, end-off)
	runtime.KeepAlive(f)
	return err == nil
}
