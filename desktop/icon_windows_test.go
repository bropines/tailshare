//go:build windows && (amd64 || arm64)

package main

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestExplorerIcon(t *testing.T) {
	// Resource index 0 is shared by the shell verbs and the Send To shortcut.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		t.Fatal(err)
	}
	count, _, err := windows.NewLazySystemDLL("shell32.dll").NewProc("ExtractIconExW").Call(
		uintptr(unsafe.Pointer(path)), 0xffffffff, 0, 0, 0)
	if count == 0 || uint32(count) == 0xffffffff {
		t.Fatalf("no executable icon: %v", err)
	}
}
