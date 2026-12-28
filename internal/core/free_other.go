//go:build !linux && !darwin && !windows

package core

func freeSpace(string) int64 { return -1 }
