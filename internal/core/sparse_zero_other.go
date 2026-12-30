//go:build !linux && !windows

package core

import "os"

// Extension uses WriteAt on every platform. Replace existing bytes explicitly.
func sparseZero(_ *os.File, _, _ int64) bool { return false }
