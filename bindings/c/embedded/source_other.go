//go:build !unix

// SPDX-License-Identifier: BSD-3-Clause
package main

import "os"

func openSource(path string) (*os.File, error) { return os.Open(path) }
