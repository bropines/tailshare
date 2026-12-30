package daemon

import (
	"os"
	"path/filepath"
	"syscall"

	ts "github.com/bropines/tailshare"
)

// Deny other write and delete opens. Never unlink the marker on release:
// the kernel handle, not the marker's existence, represents ownership.
func claimDirectory(dir string) (*os.File, error) {
	name := filepath.Join(dir, ".tailshare-profile.lock")
	path, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE, syscall.FILE_SHARE_READ, nil, syscall.OPEN_ALWAYS, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err == syscall.Errno(32) {
		return nil, ts.ErrBusy
	} // ERROR_SHARING_VIOLATION
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), name)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != 0 {
		f.Close()
		return nil, ts.ErrFile
	}
	return f, nil
}
