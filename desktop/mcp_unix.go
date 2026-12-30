//go:build !windows

package main

import "os"

func secureMCPDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 {
		return os.ErrPermission
	}
	return nil
}
