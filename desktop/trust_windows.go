package main

import (
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// Read Network List Manager on a single COM thread. Do not change the
// Windows category or assume that a reused subnet identifies the network.
// Vtable slots below follow netlistmgr.h (IUnknown + IDispatch).
type nlmObject struct{ table *[20]uintptr }

func (o *nlmObject) release() { syscall.SyscallN(o.table[2], uintptr(unsafe.Pointer(o))) }
func (o *nlmObject) get(slot int, dest unsafe.Pointer) bool {
	hr, _, _ := syscall.SyscallN(o.table[slot], uintptr(unsafe.Pointer(o)), uintptr(dest))
	return int32(hr) == 0
}
func networkIDs() map[string]string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if win.CoInitializeEx(nil, win.COINIT_MULTITHREADED) < 0 {
		return nil
	}
	defer win.CoUninitialize()
	cls := win.CLSID{Data1: 0xdcb00c01, Data2: 0x570f, Data3: 0x4a9b, Data4: [8]byte{0x8d, 0x69, 0x19, 0x9f, 0xdb, 0xa5, 0x72, 0x3b}}
	iid := win.IID(cls)
	iid.Data1 = 0xdcb00000
	var ptr unsafe.Pointer
	if win.CoCreateInstance(&cls, nil, win.CLSCTX_INPROC_SERVER|win.CLSCTX_LOCAL_SERVER, &iid, &ptr) < 0 || ptr == nil {
		return nil
	}
	m := (*nlmObject)(ptr)
	defer m.release()
	var iter *nlmObject
	if !m.get(9, unsafe.Pointer(&iter)) || iter == nil {
		return nil
	}
	defer iter.release()
	ids := map[string]string{}
	for {
		var conn *nlmObject
		var count uint32
		hr, _, _ := syscall.SyscallN(iter.table[8], uintptr(unsafe.Pointer(iter)), 1, uintptr(unsafe.Pointer(&conn)), uintptr(unsafe.Pointer(&count)))
		if int32(hr) != 0 || count != 1 || conn == nil {
			break
		}
		var a, n windows.GUID
		var network *nlmObject
		if conn.get(12, unsafe.Pointer(&a)) && conn.get(7, unsafe.Pointer(&network)) && network != nil {
			if network.get(11, unsafe.Pointer(&n)) && n != (windows.GUID{}) {
				key := strings.ToLower(a.String())
				if old, ok := ids[key]; ok && old != n.String() {
					ids[key] = ""
				} else {
					ids[key] = n.String()
				}
			}
			network.release()
		}
		conn.release()
	}
	return ids
}

func trustedCandidates() map[string]string {
	ids := networkIDs()
	if len(ids) == 0 {
		return nil
	}
	size := uint32(16 << 10)
	var first *windows.IpAdapterAddresses
	for tries := 0; tries < 3; tries++ {
		if size == 0 || size > 4<<20 {
			return nil
		}
		buf := make([]byte, size)
		first = (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, 0, 0, first, &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return nil
		}
		first = nil
	}
	result := map[string]string{}
	for a := first; a != nil; a = a.Next {
		id := ids[strings.ToLower(windows.BytePtrToString(a.AdapterName))]
		if id == "" || a.OperStatus != windows.IfOperStatusUp || (a.IfType != 6 && a.IfType != 71) || virtualName(windows.UTF16PtrToString(a.Description)) {
			continue
		}
		for u := a.FirstUnicastAddress; u != nil; u = u.Next {
			ip := u.Address.IP()
			if ip != nil && ip.To4() != nil && ip.IsPrivate() {
				result[ip.String()] = id
			}
		}
	}
	return result
}

const persistentAuto = true
