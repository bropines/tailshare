//go:build !unix && !windows

package core

import "os"

// SingleLink fails closed on platforms without a checked link count.
func SingleLink(*os.File) bool { return false }
