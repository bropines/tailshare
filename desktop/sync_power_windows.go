package main

import (
	"golang.org/x/sys/windows"
	"unsafe"
)

func init() {
	power := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemPowerStatus")
	externalPower = func() bool {
		var status struct {
			AC, Battery, Percent, Flag byte
			Life, Full                 uint32
		}
		ok, _, _ := power.Call(uintptr(unsafe.Pointer(&status)))
		return ok != 0 && status.AC == 1
	}
}
