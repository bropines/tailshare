// SPDX-License-Identifier: AGPL-3.0-only
//go:build !windows

package client

import "os"

func privateAccess(_ *os.File, st os.FileInfo) bool { return st.Mode().Perm()&0077 == 0 }
func createPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
}
