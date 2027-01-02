//go:build unix

// SPDX-License-Identifier: BSD-3-Clause
package profileacl

import (
	"os"
	"syscall"
)

func Private(_ *os.File, st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == os.Geteuid() && st.Mode().Perm()&0077 == 0 && (st.IsDir() || sys.Nlink == 1)
}
