package core

import (
	"encoding/binary"
	"os"
	"runtime"
	"syscall"
)

func sparseZero(f *os.File, off, end int64) bool {
	// FSCTL_SET_SPARSE allows NTFS to avoid allocating a gap on extension.
	// FSCTL_SET_ZERO_DATA uses an exclusive end offset and preserves EOF.
	const setSparse, setZeroData = 0x0900C4, 0x0980C8
	var returned uint32
	handle := syscall.Handle(f.Fd())
	defer runtime.KeepAlive(f)
	if err := syscall.DeviceIoControl(handle, setSparse, nil, 0, nil, 0, &returned, nil); err != nil {
		return false
	}
	if end <= off {
		return true
	}
	var request [16]byte
	binary.LittleEndian.PutUint64(request[:], uint64(off))
	binary.LittleEndian.PutUint64(request[8:], uint64(end))
	return syscall.DeviceIoControl(handle, setZeroData, &request[0], uint32(len(request)), nil, 0, &returned, nil) == nil
}
