package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

var trayOwner atomic.Uintptr

var errClip = errors.New("Windows text clipboard unavailable")

func readClip() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !win.OpenClipboard(0) {
		return "", errClip
	}
	defer win.CloseClipboard()
	h := win.HGLOBAL(win.GetClipboardData(win.CF_UNICODETEXT))
	if h == 0 {
		return "", errClip
	}
	bytes, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalSize").Call(uintptr(h))
	if bytes < 2 {
		return "", errClip
	}
	ptr := win.GlobalLock(h)
	if ptr == nil {
		return "", errClip
	}
	defer win.GlobalUnlock(h)
	chars := unsafe.Slice((*uint16)(ptr), min(bytes/2, 65537))
	for i, r := range chars {
		if r == 0 {
			return syscall.UTF16ToString(chars[:i]), nil
		}
	}
	return "", errors.New("invalid or oversized clipboard")
}

func writeClip(value string) error {
	data, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h := win.GlobalAlloc(win.GMEM_MOVEABLE, uintptr(len(data)*2))
	if h == 0 {
		return errClip
	}
	defer func() {
		if h != 0 {
			win.GlobalFree(h)
		}
	}()
	ptr := win.GlobalLock(h)
	if ptr == nil {
		return errClip
	}
	copy(unsafe.Slice((*uint16)(ptr), len(data)), data)
	win.GlobalUnlock(h)
	// EmptyClipboard with a null owner can erase the old clipboard and
	// leave SetClipboardData unable to install the new value.
	owner := win.HWND(trayOwner.Load())
	if owner == 0 {
		owner = win.GetConsoleWindow()
	}
	if owner == 0 || !win.OpenClipboard(owner) {
		return errClip
	}
	defer win.CloseClipboard()
	if !win.EmptyClipboard() || win.SetClipboardData(win.CF_UNICODETEXT, win.HANDLE(h)) == 0 {
		return errClip
	}
	h = 0
	return nil
}

func wide(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }
func showConsole() {
	if h := win.GetConsoleWindow(); h != 0 {
		win.ShowWindow(h, win.SW_RESTORE)
		win.SetForegroundWindow(h)
	}
}

func trayMenu(h win.HWND, quit context.CancelFunc, fp string) {
	menu := win.CreatePopupMenu()
	if menu == 0 {
		return
	}
	defer win.DestroyMenu(menu)
	for i, label := range []string{"Show TailShare", "Copy my fingerprint", "Quit TailShare"} {
		item := win.MENUITEMINFO{FMask: win.MIIM_ID | win.MIIM_STRING, WID: uint32(i + 1), DwTypeData: wide(label)}
		item.CbSize = uint32(unsafe.Sizeof(item))
		win.InsertMenuItem(menu, uint32(i), true, &item)
	}
	var pos win.POINT
	win.GetCursorPos(&pos)
	win.SetForegroundWindow(h)
	switch win.TrackPopupMenu(menu, win.TPM_RETURNCMD|win.TPM_RIGHTBUTTON, pos.X, pos.Y, 0, h, nil) {
	case 1:
		showConsole()
	case 2:
		if writeClip(fp) != nil {
			win.MessageBox(h, wide("Clipboard unavailable"), wide("TailShare"), win.MB_OK)
		}
	case 3:
		quit()
	}
	win.PostMessage(h, win.WM_NULL, 0, 0)
}

// Keep all window and shell lifecycle operations on the tray thread. Balloons
// contain generic status only. Consent is always explicit in the console.
func startTray(quit context.CancelFunc, fp string) (func(string), func()) {
	const trayMessage = win.WM_APP + 1
	const notifyMessage = win.WM_APP + 2
	ready := make(chan win.HWND, 1)
	messages := make(chan string, 16)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		defer close(ready)
		taskbar := win.RegisterWindowMessage(wide("TaskbarCreated"))
		var icon win.NOTIFYICONDATA
		proc := func(h win.HWND, msg uint32, w, l uintptr) uintptr {
			switch msg {
			case taskbar:
				if taskbar != 0 && icon.HWnd != 0 {
					win.Shell_NotifyIcon(win.NIM_ADD, &icon)
				}
			case trayMessage:
				switch l {
				case win.WM_RBUTTONUP:
					trayMenu(h, quit, fp)
				case win.WM_LBUTTONUP, 0x405:
					showConsole()
				}
			case notifyMessage:
				select {
				case label := <-messages:
					balloon := icon
					balloon.UFlags = win.NIF_INFO
					balloon.DwInfoFlags = win.NIIF_INFO | win.NIIF_RESPECT_QUIET_TIME
					copy(balloon.SzInfoTitle[:], syscall.StringToUTF16("TailShare"))
					copy(balloon.SzInfo[:], syscall.StringToUTF16(label))
					win.Shell_NotifyIcon(win.NIM_MODIFY, &balloon)
				default:
				}
			case win.WM_DESTROY:
				trayOwner.Store(0)
				win.Shell_NotifyIcon(win.NIM_DELETE, &icon)
				win.PostQuitMessage(0)
			default:
				return win.DefWindowProc(h, msg, w, l)
			}
			return 0
		}
		cl := win.WNDCLASSEX{LpfnWndProc: syscall.NewCallback(proc), HInstance: win.GetModuleHandle(nil), LpszClassName: wide("TailShareDesktop")}
		cl.CbSize = uint32(unsafe.Sizeof(cl))
		if win.RegisterClassEx(&cl) == 0 {
			return
		}
		h := win.CreateWindowEx(0, cl.LpszClassName, wide("TailShare"), 0, 0, 0, 0, 0, 0, 0, cl.HInstance, nil)
		if h == 0 {
			return
		}
		icon = win.NOTIFYICONDATA{CbSize: uint32(unsafe.Sizeof(icon)), HWnd: h, UID: 1, UFlags: win.NIF_ICON | win.NIF_MESSAGE | win.NIF_TIP, UCallbackMessage: trayMessage, HIcon: win.LoadIcon(0, win.MAKEINTRESOURCE(win.IDI_APPLICATION))}
		copy(icon.SzTip[:], syscall.StringToUTF16("TailShare"))
		if !win.Shell_NotifyIcon(win.NIM_ADD, &icon) {
			win.DestroyWindow(h)
			return
		}
		trayOwner.Store(uintptr(h))
		ready <- h
		var msg win.MSG
		for win.GetMessage(&msg, 0, 0, 0) > 0 {
			win.TranslateMessage(&msg)
			win.DispatchMessage(&msg)
		}
	}()
	h := <-ready
	if h == 0 {
		return func(string) {}, func() {}
	}
	return func(s string) {
			select {
			case messages <- s:
				win.PostMessage(h, notifyMessage, 0, 0)
			default:
			}
		}, func() {
			win.PostMessage(h, win.WM_CLOSE, 0, 0)
			// A native modal window must not prevent process shutdown.
			select {
			case <-done:
			case <-time.After(time.Second):
			}
		}
}

// Preserve Windows download warnings even after a transfer over a trusted link.
// FAT/exFAT and some shares have no named streams.
func markDownload(path string) error {
	err := os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0600)
	if errors.Is(err, windows.ERROR_INVALID_NAME) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return nil
	}
	return err
}
