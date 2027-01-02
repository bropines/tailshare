// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"path/filepath"
	"testing"
)

func TestNoCredentialOnCommandLine(t *testing.T) {
	profile := t.TempDir()
	for _, args := range [][]string{
		{"login", "--profile", profile, "--auth-key", "unsafe"},
		{"login", "--profile", profile, "--auth-key-file", filepath.Join(profile, "other")},
		{"login", "--profile", profile, "--ephemeral"},
		{"receive", "--profile", profile, "--peer", "test"},
		{"send", "--profile", profile, "--file", "relative"},
	} {
		if _, _, err := parse(args); err == nil {
			t.Fatal("unsafe options")
		}
	}
	if _, _, err := parse([]string{"login", "--profile", profile, "--auth-key-file", filepath.Join(profile, "tsnet.auth")}); err != nil {
		t.Fatal(err)
	}
}
