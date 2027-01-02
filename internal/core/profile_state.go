// SPDX-License-Identifier: BSD-3-Clause
package core

import (
	"os"
	"path/filepath"
	"strings"
)

// Reserved names are rejected even in a closed profile, including when
// the application is currently using only the ordinary TCP adapter.
func ReservedProfileName(name string) bool {
	switch strings.ToLower(name) {
	case "identity.pem", "tsnet.auth", "tailscaled.state":
		return true
	}
	return false
}

// PublicTree takes a resolved absolute directory. Stop at any private state
// marker, including inside the state of a different (possibly closed) handle.
func PublicTree(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	for {
		for _, name := range []string{"identity.pem", "tsnet.auth", "tailscaled.state"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				return false
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return true
		}
		dir = up
	}
}
