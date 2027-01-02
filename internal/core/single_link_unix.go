//go:build unix

package core

import (
	"os"
	"syscall"
)

// SingleLink checks the opened object, so a link outside the approved tree
// cannot be published merely by giving it another name inside the tree.
func SingleLink(f *os.File) bool {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	info, ok := st.Sys().(*syscall.Stat_t)
	return ok && info.Nlink == 1
}
