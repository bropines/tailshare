//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package daemon

import "os"

func claimDirectory(string) (*os.File, error) { return nil, os.ErrInvalid }
