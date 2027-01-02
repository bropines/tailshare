//go:build !windows && !unix

// SPDX-License-Identifier: BSD-3-Clause
package profileacl

import "os"

func Private(_ *os.File, _ os.FileInfo) bool { return false }
