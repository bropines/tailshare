//go:build legacy_gui

package main

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func init() {
	launchShare = shareExplorer
	launchDesktop = func() {
		if err := launchWindows(nil); err != nil {
			win.MessageBox(0, wide(err.Error()), wide("TailShare"), win.MB_OK)
		}
	}
}

const (
	guiWake  = win.WM_APP + 10
	guiTray  = win.WM_APP + 11
	pageSend = iota
	pageInbox
	pagePair
	pageNetwork
	pageSettings
)

type windowAction struct {
	key  string
	rect win.RECT
	run  func()
}
type desktopWindow struct {
	draining                            bool
	h                                   win.HWND
	ctx                                 context.Context
	cancel                              context.CancelFunc
	callbacks                           chan func()
	workers                             sync.WaitGroup
	edit, key, addr                     win.HWND
	quota, rate, streams                win.HWND
	limitError                          string
	attachDraft                         bool
	preview                             win.HWND
	selection                           []string
	sharedDraft                         *sharedDraft
	editPos                             map[win.HWND]win.RECT
	editShown                           map[win.HWND]bool
	fonts                               map[fontKey]win.HFONT
	corners                             map[cornerKey]win.HBITMAP
	icon                                win.NOTIFYICONDATA
	tray                                bool
	dark                                bool
	editBrush                           win.HBRUSH
	variable                            bool
	scale, width, height                int32
	actions                             []windowAction
	hover, down, focus                  string
	page, peerOffset, inIndex, netIndex int
	session                             *guiSession
	generation                          int
	switching, refreshing               bool
	peers                               []guiPeer
	peer                                string
	lanIPs                              []string
	inbox                               guiInbox
	scheduler
	current int

	status  string
	problem bool
	qr      []uint32
	modal   bool
	closing bool
}

func (g *desktopWindow) invalidate() { win.InvalidateRect(g.h, nil, false) }
func (g *desktopWindow) post(f func()) bool {
	select {
	case <-g.ctx.Done():
		return false
	case g.callbacks <- f:
		win.PostMessage(g.h, guiWake, 0, 0)
		return true
	default:
		return false
	}
}

// Wake messages are hints. A nested Windows dialog can consume a signal
// without executing the callback. Drain a bounded FIFO snapshot so the
// last transfer event cannot remain parked behind an earlier progress event.
func (g *desktopWindow) drainCallbacks() {
	if g.draining {
		return
	}
	g.draining = true
	defer func() { g.draining = false }()
	for n := len(g.callbacks); n > 0; n-- {
		f := <-g.callbacks
		if !g.closing {
			f()
		}
	}
}
func (g *desktopWindow) worker(f func()) {
	g.workers.Add(1)
	go func() { defer g.workers.Done(); f() }()
}
func (g *desktopWindow) note(message string, err error) {
	g.status, g.problem = message, false
	if err != nil {
		g.status = err.Error()
		g.problem = true
	}
	g.invalidate()
}
func (g *desktopWindow) nav(page int) {
	g.page = page
	g.attachDraft = false
	clear(g.actions)
	g.actions = nil
	g.focus, g.hover = "", ""
	win.SetFocus(g.h)
	g.invalidate()
}
func (g *desktopWindow) reveal() {
	win.ShowWindow(g.h, win.SW_RESTORE)
	win.SetForegroundWindow(g.h)
}
func (g *desktopWindow) hide() {
	if !g.tray {
		win.ShowWindow(g.h, win.SW_MINIMIZE)
		return
	}
	win.ShowWindow(g.h, win.SW_HIDE)
	// No backing bitmap or QR image is needed while the window is hidden.
	g.qr = nil
	g.dropCorners()
	if len(g.running) == 0 {
		go debug.FreeOSMemory()
	}
}
func (g *desktopWindow) ask(title, message string) bool {
	if g.modal {
		return false
	}
	g.modal = true
	defer func() { g.modal = false }()
	return win.MessageBox(g.h, wide(message), wide(title), win.MB_YESNO|win.MB_ICONQUESTION|win.MB_DEFBUTTON2) == win.IDYES
}
func (g *desktopWindow) exit() {
	if g.modal || g.closing {
		return
	}
	if (len(g.running) > 0 || len(g.inbox.waiting) != 0) && !g.ask("Выйти из TailShare?", "Все активные передачи будут остановлены.") {
		return
	}
	g.closing = true
	g.cancelAll()
	g.cancel()
	if g.session != nil {
		g.session.close()
	}
	win.DestroyWindow(g.h)
}

func (g *desktopWindow) trayMenu() {
	menu := win.CreatePopupMenu()
	if menu == 0 {
		return
	}
	defer win.DestroyMenu(menu)
	for i, label := range []string{"Открыть TailShare", "Входящие", "Завершить работу"} {
		item := win.MENUITEMINFO{FMask: win.MIIM_ID | win.MIIM_STRING, WID: uint32(i + 1), DwTypeData: wide(label)}
		item.CbSize = uint32(unsafe.Sizeof(item))
		win.InsertMenuItem(menu, uint32(i), true, &item)
	}
	var pos win.POINT
	win.GetCursorPos(&pos)
	win.SetForegroundWindow(g.h)
	switch win.TrackPopupMenu(menu, win.TPM_RETURNCMD|win.TPM_RIGHTBUTTON, pos.X, pos.Y, 0, g.h, nil) {
	case 1:
		g.reveal()
	case 2:
		g.nav(pageInbox)
		g.reveal()
	case 3:
		g.exit()
	}
	win.PostMessage(g.h, win.WM_NULL, 0, 0)
}
func (g *desktopWindow) balloon(msg string) {
	if !g.tray {
		return
	}
	icon := g.icon
	icon.UFlags = win.NIF_INFO
	icon.DwInfoFlags = win.NIIF_INFO | win.NIIF_RESPECT_QUIET_TIME
	copy(icon.SzInfoTitle[:], syscall.StringToUTF16("TailShare"))
	copy(icon.SzInfo[:], syscall.StringToUTF16(msg))
	win.Shell_NotifyIcon(win.NIM_MODIFY, &icon)
}
func (g *desktopWindow) at(l uintptr) windowAction {
	x, y := int32(int16(l)), int32(int16(l>>16))
	for _, a := range g.actions {
		r := a.rect
		if x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom {
			return a
		}
	}
	return windowAction{}
}

// Shared order for Tab navigation, visibility, DPI and theme changes.
func (g *desktopWindow) editControls() [7]win.HWND {
	return [7]win.HWND{g.edit, g.addr, g.key, g.quota, g.rate, g.streams, g.preview}
}
func (g *desktopWindow) keyboard(msg win.MSG) bool {
	if msg.Message != win.WM_KEYDOWN || g.modal {
		return false
	}
	switch msg.WParam {
	case win.VK_TAB:
		var order []windowAction
		order = append(order, g.actions...)
		for _, e := range g.editControls() {
			if !g.editShown[e] {
				continue
			}
			order = append(order, windowAction{key: fmt.Sprint(e), run: func() { win.SetFocus(e) }})
		}
		if len(order) == 0 {
			return true
		}
		i := -1
		for j, a := range order {
			if a.key == g.focus || (msg.HWnd != g.h && a.key == fmt.Sprint(msg.HWnd)) {
				i = j
			}
		}
		step := 1
		if win.GetKeyState(win.VK_SHIFT) < 0 {
			step = -1
		}
		a := order[(i+step+len(order))%len(order)]
		win.SetFocus(g.h)
		g.focus = a.key
		for _, e := range g.editControls() {
			if a.key == fmt.Sprint(e) {
				a.run()
			}
		}
		g.invalidate()
		return true
	case win.VK_RETURN, win.VK_SPACE:
		if msg.HWnd == g.h && g.focus != "" && msg.LParam&(1<<30) == 0 {
			for _, a := range g.actions {
				if a.key == g.focus {
					a.run()
					return true
				}
			}
		}
	case win.VK_ESCAPE:
		if msg.HWnd != g.h {
			win.SetFocus(g.h)
		} else {
			g.hide()
		}
		return true
	case win.VK_F5:
		g.refresh()
		return true
	case 'A':
		if win.GetKeyState(win.VK_CONTROL) < 0 && msg.HWnd != g.h {
			win.SendMessage(msg.HWnd, win.EM_SETSEL, 0, ^uintptr(0))
			return true
		}
	}
	return false
}

func windowsDesktop() { runDesktop(nil, nil) }
func runDesktop(listener net.Listener, request *shareRequest) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// Disconnect this process only. Never hide an existing terminal window.
	windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole").Call()
	dpi := windows.NewLazySystemDLL("user32.dll").NewProc("SetProcessDpiAwarenessContext")
	if dpi.Find() == nil {
		dpi.Call(^uintptr(3))
	}
	if win.CoInitializeEx(nil, win.COINIT_APARTMENTTHREADED) >= 0 {
		defer win.CoUninitialize()
	}
	g := &desktopWindow{callbacks: make(chan func(), 256), page: pageSend, scale: 96, fonts: map[fontKey]win.HFONT{}, editPos: map[win.HWND]win.RECT{}, editShown: map[win.HWND]bool{}}
	g.ctx, g.cancel = context.WithCancel(context.Background())
	defer g.cancel()
	taskbar := win.RegisterWindowMessage(wide("TaskbarCreated"))
	arrow := win.LoadCursor(0, win.MAKEINTRESOURCE(win.IDC_ARROW))
	hand := win.LoadCursor(0, win.MAKEINTRESOURCE(win.IDC_HAND))
	copyParam := windows.NewLazySystemDLL("kernel32.dll").NewProc("RtlMoveMemory")
	proc := func(h win.HWND, msg uint32, w, l uintptr) uintptr {
		if g.h == 0 {
			return win.DefWindowProc(h, msg, w, l)
		}
		switch msg {
		case guiWake:
			g.drainCallbacks()
		case taskbar:
			if taskbar != 0 {
				g.tray = win.Shell_NotifyIcon(win.NIM_ADD, &g.icon)
				if !g.tray {
					g.reveal()
				}
			}
		case guiTray:
			switch l {
			case win.WM_RBUTTONUP:
				g.trayMenu()
			case win.WM_LBUTTONUP:
				g.reveal()
			case 0x405:
				g.nav(pageInbox)
				g.reveal()
			}
		case win.WM_SIZE:
			if w != 1 {
				g.invalidate()
			}
		case win.WM_GETMINMAXINFO:
			// lParam is owned by USER32. Copy just the minimum-size field.
			if l != 0 {
				minSize := win.POINT{X: 760, Y: 540}
				copyParam.Call(l+unsafe.Offsetof(win.MINMAXINFO{}.PtMinTrackSize), uintptr(unsafe.Pointer(&minSize)), unsafe.Sizeof(minSize))
			}
		case win.WM_DPICHANGED:
			if l == 0 {
				return 0
			}
			var r win.RECT
			copyParam.Call(uintptr(unsafe.Pointer(&r)), l, unsafe.Sizeof(r))
			win.SetWindowPos(h, 0, r.Left, r.Top, r.Right-r.Left, r.Bottom-r.Top, win.SWP_NOZORDER|win.SWP_NOACTIVATE)
			g.invalidate()
		case win.WM_ERASEBKGND:
			return 1
		case win.WM_DROPFILES:
			g.drop(win.HDROP(w))
		case win.WM_SETTINGCHANGE, win.WM_THEMECHANGED:
			if g.edit != 0 && g.key != 0 && g.addr != 0 {
				g.applyTheme()
			}
			return win.DefWindowProc(h, msg, w, l)
		case win.WM_CTLCOLOREDIT, win.WM_CTLCOLORSTATIC:
			if g.editBrush == 0 {
				return win.DefWindowProc(h, msg, w, l)
			}
			win.SetTextColor(win.HDC(w), colorRef(g.textColor(ink)))
			win.SetBkColor(win.HDC(w), colorRef(g.fillColor(fieldBase)))
			return uintptr(g.editBrush)
		case win.WM_PAINT:
			g.paint()
		case win.WM_MOUSEMOVE:
			a := g.at(l)
			if g.hover != a.key {
				g.hover = a.key
				g.invalidate()
			}
			if a.run != nil {
				win.SetCursor(hand)
			}
		case win.WM_LBUTTONDOWN:
			win.SetFocus(h)
			g.focus = ""
			g.down = g.at(l).key
			win.SetCapture(h)
			g.invalidate()
		case win.WM_LBUTTONUP:
			a, down := g.at(l), g.down
			g.down = ""
			win.ReleaseCapture()
			if a.run != nil && a.key == down && !g.modal {
				a.run()
			}
			g.invalidate()
		case win.WM_CAPTURECHANGED:
			g.down = ""
		case win.WM_COMMAND:
			if l != 0 && win.HWND(l) == g.key && w>>16 == win.EN_CHANGE {
				text := editText(g.key)
				if len(text) == 64 && validPin(strings.ToLower(text)) {
					putText(g.key, formatKey(text))
				}
			}
			if w>>16 == win.EN_SETFOCUS || w>>16 == win.EN_KILLFOCUS {
				g.invalidate()
			}
		case win.WM_CLOSE:
			if g.tray {
				g.hide()
			} else {
				g.exit()
			}
		case win.WM_DESTROY:
			trayOwner.Store(0)
			if g.tray {
				win.Shell_NotifyIcon(win.NIM_DELETE, &g.icon)
			}
			win.PostQuitMessage(0)
		default:
			return win.DefWindowProc(h, msg, w, l)
		}
		return 0
	}
	icon := makeDesktopIcon()
	if icon == 0 {
		icon = win.LoadIcon(0, win.MAKEINTRESOURCE(win.IDI_APPLICATION))
	} else {
		defer win.DestroyIcon(icon)
	}
	class := win.WNDCLASSEX{LpfnWndProc: syscall.NewCallback(proc), HInstance: win.GetModuleHandle(nil), LpszClassName: wide("TailShareWindow"), HCursor: arrow, HIcon: icon, HIconSm: icon}
	class.CbSize = uint32(unsafe.Sizeof(class))
	if win.RegisterClassEx(&class) == 0 {
		win.MessageBox(0, wide("Не удалось зарегистрировать окно"), wide("TailShare"), win.MB_OK)
		return
	}
	sw, sh := win.GetSystemMetrics(win.SM_CXSCREEN), win.GetSystemMetrics(win.SM_CYSCREEN)
	dc := win.GetDC(0)
	d := max(int32(96), win.GetDeviceCaps(dc, win.LOGPIXELSX))
	win.ReleaseDC(0, dc)
	width, height := min(sw-32, 1080*d/96), min(sh-80, 748*d/96)
	g.h = win.CreateWindowEx(0, class.LpszClassName, wide("TailShare"), win.WS_OVERLAPPEDWINDOW|win.WS_CLIPCHILDREN, (sw-width)/2, (sh-height)/2, width, height, 0, 0, class.HInstance, nil)
	if g.h == 0 {
		win.MessageBox(0, wide("Не удалось открыть окно"), wide("TailShare"), win.MB_OK)
		return
	}
	g.edit = g.createEdit(win.ES_MULTILINE|win.ES_AUTOVSCROLL|win.ES_WANTRETURN|win.WS_VSCROLL, 65536)
	g.key = g.createEdit(win.ES_MULTILINE|win.ES_AUTOVSCROLL|win.ES_AUTOHSCROLL, 512)
	g.addr = g.createEdit(win.ES_AUTOHSCROLL, 132)
	g.quota = g.createEdit(win.ES_NUMBER, 8)
	g.rate = g.createEdit(win.ES_NUMBER, 10)
	g.streams = g.createEdit(win.ES_NUMBER, 10)
	g.preview = g.createEdit(win.ES_READONLY|win.ES_MULTILINE|win.WS_VSCROLL, 128<<10)
	if g.edit == 0 || g.key == 0 || g.addr == 0 || g.quota == 0 || g.rate == 0 || g.streams == 0 || g.preview == 0 {
		win.DestroyWindow(g.h)
		return
	}
	g.variable = windows.RtlGetVersion().BuildNumber >= 22000
	g.applyTheme()
	defer func() { win.DeleteObject(win.HGDIOBJ(g.editBrush)) }()
	g.icon = win.NOTIFYICONDATA{HWnd: g.h, UID: 1, UFlags: win.NIF_ICON | win.NIF_MESSAGE | win.NIF_TIP, UCallbackMessage: guiTray, HIcon: icon}
	g.icon.CbSize = uint32(unsafe.Sizeof(g.icon))
	copy(g.icon.SzTip[:], syscall.StringToUTF16("TailShare"))
	g.tray = win.Shell_NotifyIcon(win.NIM_ADD, &g.icon)
	trayOwner.Store(uintptr(g.h))
	win.DragAcceptFiles(g.h, true)
	win.ShowWindow(g.h, win.SW_SHOW)
	g.connect("")
	if request != nil && g.stageSelection(request) {
		signalStaged()
	}
	if listener != nil {
		g.worker(func() { g.serveSelections(listener) })
	}
	var msg win.MSG
	for {
		// Also service work queued while a modal UI owned the message loop.
		g.drainCallbacks()
		if win.GetMessage(&msg, 0, 0, 0) <= 0 {
			break
		}
		if g.keyboard(msg) {
			continue
		}
		win.TranslateMessage(&msg)
		win.DispatchMessage(&msg)
	}
	g.cancel()
	if listener != nil {
		listener.Close()
	}
	g.cancelAll()
	g.workers.Wait()
	g.dropFonts()
	g.dropCorners()
}
func (g *desktopWindow) createEdit(style uint32, limit uintptr) win.HWND {
	h := win.CreateWindowEx(0, wide("EDIT"), nil, win.WS_CHILD|style, 0, 0, 0, 0, g.h, 0, win.GetModuleHandle(nil), nil)
	win.SendMessage(h, win.EM_SETLIMITTEXT, limit, 0)
	return h
}
func editText(h win.HWND) string {
	data := make([]uint16, 1+win.SendMessage(h, win.WM_GETTEXTLENGTH, 0, 0))
	win.SendMessage(h, win.WM_GETTEXT, uintptr(len(data)), uintptr(unsafe.Pointer(&data[0])))
	return syscall.UTF16ToString(data)
}
func putText(h win.HWND, t string) {
	text := wide(t)
	win.SendMessage(h, win.WM_SETTEXT, 0, uintptr(unsafe.Pointer(text)))
	runtime.KeepAlive(text)
}
