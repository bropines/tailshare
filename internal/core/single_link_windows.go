package core

import (
	"os"
	"syscall"
)

// SingleLink checks the opened object, not its path.
func SingleLink(f *os.File) bool {
	raw, err := f.SyscallConn()
	if err != nil {
		return false
	}
	var st syscall.ByHandleFileInformation
	var query error
	err = raw.Control(func(fd uintptr) { query = syscall.GetFileInformationByHandle(syscall.Handle(fd), &st) })
	return err == nil && query == nil && st.NumberOfLinks == 1 && st.FileAttributes&(syscall.FILE_ATTRIBUTE_DIRECTORY|syscall.FILE_ATTRIBUTE_REPARSE_POINT) == 0
}
