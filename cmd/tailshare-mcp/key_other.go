//go:build !linux && !darwin

package main

import "os"

// On Windows the host must provision an owner-only directory and key ACL.
func openKey(path string) (*os.File, error) { return os.Open(path) }
func privateKey(st os.FileInfo) bool        { return true }
