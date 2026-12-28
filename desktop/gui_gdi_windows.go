package main

import (
	"strings"
	"syscall"
	"unsafe"

	"github.com/lxn/win"
)

// Colors are specified in RGB, converted to Win32 COLORREF at the drawing boundary.
const (
	ink     = 0x172b38
	muted   = 0x566d7c
	rail    = 0x102937
	rail2   = 0x1e4050
	dim     = 0xaac3cb
	sea     = 0x08776c
	seaDark = 0x065e57
	mint    = 0x89f3ce
	light   = 0xe0f6ee
	fog     = 0xf2f6f7
	white   = 0xffffff
	line    = 0xdce6e9
	red     = 0x9c3438
	rose    = 0xfce9e7
)

func colorRef(rgb int) win.COLORREF { return win.COLORREF((rgb&255)<<16 | (rgb & 0xff00) | rgb>>16) }

type fontKey struct {
	size, weight int32
	family       string
}

func (g *desktopWindow) px(n int32) int32 { return (n*g.scale + 48) / 96 }
func (g *desktopWindow) rect(x, y, w, h int32) win.RECT {
	return win.RECT{Left: g.px(x), Top: g.px(y), Right: g.px(x + w), Bottom: g.px(y + h)}
}
func (g *desktopWindow) dropFonts() {
	for _, f := range g.fonts {
		win.DeleteObject(win.HGDIOBJ(f))
	}
	clear(g.fonts)
}
func (g *desktopWindow) font(sz, wt int32, family string) win.HFONT {
	if g.variable {
		switch family {
		case "Segoe UI":
			family = "Segoe UI Variable Text"
			if sz >= 21 {
				family = "Segoe UI Variable Display"
			}
		case "Segoe MDL2 Assets":
			family = "Segoe Fluent Icons"
		}
	}
	key := fontKey{sz, wt, family}
	if f := g.fonts[key]; f != 0 {
		return f
	}
	lf := win.LOGFONT{LfHeight: -g.px(sz), LfWeight: wt, LfQuality: 5}
	copy(lf.LfFaceName[:], syscall.StringToUTF16(family))
	f := win.CreateFontIndirect(&lf)
	g.fonts[key] = f
	return f
}

type canvas struct {
	*desktopWindow
	dc    win.HDC
	edits map[win.HWND]win.RECT
}

func (c *canvas) box(x, y, w, h, r int32, color int) {
	if w <= 0 || h <= 0 {
		return
	}
	if w >= 200 && h >= 86 && r >= 12 && (color == white || color == light) {
		c.box(x, y+1, w, h, r, line)
		c.box(x, y, w, h-1, r, line)
		x++
		y++
		w -= 2
		h -= 2
		r--
	}
	color = c.fillColor(color)
	rc := c.rect(x, y, w, h)
	brush := win.CreateBrushIndirect(&win.LOGBRUSH{LbColor: colorRef(color)})
	old := win.SelectObject(c.dc, win.HGDIOBJ(brush))
	if r == 0 {
		win.Rectangle_(c.dc, rc.Left, rc.Top, rc.Right+1, rc.Bottom+1)
	} else {
		win.RoundRect(c.dc, rc.Left, rc.Top, rc.Right, rc.Bottom, c.px(2*r), c.px(2*r))
	}
	win.SelectObject(c.dc, old)
	win.DeleteObject(win.HGDIOBJ(brush))
}
func (c *canvas) text(x, y, w, h, sz, weight int32, color int, str, font string, style uint32) {
	if str == "" || w <= 0 {
		return
	}
	rc := c.rect(x, y, w, h)
	old := win.SelectObject(c.dc, win.HGDIOBJ(c.font(sz, weight, font)))
	win.SetTextColor(c.dc, colorRef(c.textColor(color)))
	win.DrawTextEx(c.dc, wide(cleanLabel(str)), -1, &rc, win.DT_VCENTER|win.DT_SINGLELINE|win.DT_NOPREFIX|win.DT_END_ELLIPSIS|style, nil)
	win.SelectObject(c.dc, old)
}
func (c *canvas) label(x, y, w, h, sz int32, color int, str string) {
	c.text(x, y, w, h, sz, 400, color, str, "Segoe UI", 0)
}
func (c *canvas) bold(x, y, w, h, sz int32, color int, str string) {
	c.text(x, y, w, h, sz, 600, color, str, "Segoe UI", 0)
}
func (c *canvas) mono(x, y, w, h int32, color int, str string) {
	c.text(x, y, w, h, 14, 400, color, str, "Consolas", 0)
}
func (c *canvas) symbol(x, y, w, h, sz int32, color int, str string) {
	c.text(x, y, w, h, sz, 400, color, str, "Segoe MDL2 Assets", win.DT_CENTER)
}
func (c *canvas) action(key string, x, y, w, h int32, run func()) {
	if run == nil {
		return
	}
	rc := c.rect(x, y, w, h)
	c.actions = append(c.actions, windowAction{key, rc, run})
	if c.focus == key && win.GetFocus() == c.h {
		c.focusRing(rc)
	}
}
func (c *canvas) button(x, y, w, h int32, key, icon, str string, bg, fg int, run func()) {
	if run == nil {
		bg, fg = line, muted
	} else if key == c.hover || key == c.down {
		switch bg {
		case sea:
			bg = seaDark
		case rail, rail2:
			bg = 0x2d5566
		case rose:
			bg = 0xffd9d4
		case white, fog:
			bg = 0xddeeea
		default:
			bg = 0xc9ebdf
		}
	}
	c.box(x, y, w, h, 8, bg)
	off := int32(0)
	if icon != "" {
		if str == "" {
			c.symbol(x, y, w, h, 16, fg, icon)
		} else {
			c.symbol(x+8, y, 25, h, 16, fg, icon)
			off = 23
		}
	}
	c.text(x+off+4, y, w-off-8, h, 14, 600, fg, str, "Segoe UI", win.DT_CENTER)
	c.action(key, x, y, w, h, run)
}
func (c *canvas) field(h win.HWND, x, y, w, height int32) {
	border := line
	if win.GetFocus() == h {
		border = sea
	}
	c.box(x, y, w, height, 8, border)
	c.box(x+1, y+1, w-2, height-2, 7, white)
	if win.GetFocus() == h {
		c.box(x+5, y+height-3, w-10, 3, 1, c.textColor(sea))
	}
	c.edits[h] = c.rect(x+11, y+10, w-22, height-20)
}
func (c *canvas) place() {
	for _, h := range []win.HWND{c.edit, c.key, c.addr, c.quota, c.rate} {
		r, show := c.edits[h]
		if show && c.editPos[h] != r {
			c.editPos[h] = r
			f := c.font(16, 400, "Segoe UI")
			if h == c.key {
				f = c.font(15, 400, "Consolas")
			}
			win.SendMessage(h, win.WM_SETFONT, uintptr(f), 1)
			win.MoveWindow(h, r.Left, r.Top, r.Right-r.Left, r.Bottom-r.Top, true)
		}
		if c.editShown[h] != show {
			c.editShown[h] = show
			if show {
				win.ShowWindow(h, win.SW_SHOWNA)
			} else {
				win.ShowWindow(h, win.SW_HIDE)
			}
		}
	}
}
func (g *desktopWindow) paint() {
	var ps win.PAINTSTRUCT
	hdc := win.BeginPaint(g.h, &ps)
	defer win.EndPaint(g.h, &ps)
	var r win.RECT
	win.GetClientRect(g.h, &r)
	if r.Right <= 0 || r.Bottom <= 0 {
		return
	}
	// Preserve the entire layout on short displays at high scaling.
	scale := max(1, min(int32(win.GetDpiForWindow(g.h)), r.Right*96/938, r.Bottom*96/612))
	if scale != g.scale {
		for _, e := range []win.HWND{g.edit, g.key, g.addr, g.quota, g.rate} {
			win.SendMessage(e, win.WM_SETFONT, 0, 0)
		}
		g.dropFonts()
		g.scale = scale
		clear(g.editPos)
	}
	g.width, g.height = r.Right*96/scale, r.Bottom*96/scale
	dc := win.CreateCompatibleDC(hdc)
	defer win.DeleteDC(dc)
	bmp := win.CreateCompatibleBitmap(hdc, r.Right, r.Bottom)
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	prev := win.SelectObject(dc, win.HGDIOBJ(bmp))
	defer win.SelectObject(dc, prev)
	win.SelectObject(dc, win.GetStockObject(8)) // NULL_PEN
	win.SetBkMode(dc, win.TRANSPARENT)
	clear(g.actions)
	g.actions = g.actions[:0]
	c := canvas{g, dc, make(map[win.HWND]win.RECT)}
	c.render()
	c.place()
	win.BitBlt(hdc, 0, 0, r.Right, r.Bottom, dc, 0, 0, win.SRCCOPY)
}

func bitmap(width, height int32, data []uint32) win.HBITMAP {
	var pixels unsafe.Pointer
	info := win.BITMAPINFOHEADER{BiWidth: width, BiHeight: -height, BiPlanes: 1, BiBitCount: 32}
	info.BiSize = uint32(unsafe.Sizeof(info))
	bmp := win.CreateDIBSection(0, &info, 0, &pixels, 0, 0)
	if bmp != 0 {
		copy(unsafe.Slice((*uint32)(pixels), width*height), data)
	}
	return bmp
}
func makeDesktopIcon() win.HICON {
	var data [32 * 32]uint32
	for i := range data {
		x, y := i%32, i/32
		dx, dy := max(0, 7-x, x-24), max(0, 7-y, y-24)
		if dx*dx+dy*dy > 49 {
			continue
		}
		data[i] = 0xff08776c
		if y >= 16 {
			x, y = 31-x, 31-y
		}
		if x >= 6 && x <= 24 && y >= 9 && y <= 11 || x >= 18 && x <= 25 && y >= 4 && y <= 15 && (x-y >= 13 && x-y <= 16 || x+y >= 33 && x+y <= 36) {
			data[i] = 0xff89f3ce
			if i < 512 {
				data[i] = 0xffffffff
			}
		}
	}
	bmp := bitmap(32, 32, data[:])
	mask := win.CreateBitmap(32, 32, 1, 1, nil)
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	defer win.DeleteObject(win.HGDIOBJ(mask))
	return win.CreateIconIndirect(&win.ICONINFO{FIcon: 1, HbmColor: bmp, HbmMask: mask})
}
func (c *canvas) code(x, y, size int32) {
	n := c.px(size)
	if n < 1 {
		return
	}
	if len(c.qr) != int(n*n) {
		modules, err := pairingMatrix(c.session.id, c.session.fp, c.session.ip)
		if err != nil {
			c.label(x, y, size, size, 14, red, "Нет QR-кода")
			return
		}
		c.qr = modulePixels(modules, int(n))
	}
	c.drawPixels(c.px(x), c.px(y), n, c.qr)
}
func (c *canvas) drawPixels(x, y, size int32, pixels []uint32) {
	bmp := bitmap(size, size, pixels)
	if bmp == 0 {
		return
	}
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	dc := win.CreateCompatibleDC(c.dc)
	defer win.DeleteDC(dc)
	prev := win.SelectObject(dc, win.HGDIOBJ(bmp))
	defer win.SelectObject(dc, prev)
	win.BitBlt(c.dc, x, y, size, size, dc, 0, 0, win.SRCCOPY)
}

func (c *canvas) focusRing(rc win.RECT) {
	old := win.SelectObject(c.dc, win.GetStockObject(5))
	defer win.SelectObject(c.dc, old)
	for _, color := range []int{white, 0x0b2433} {
		pen := win.ExtCreatePen(0x10000, 2, &win.LOGBRUSH{LbColor: colorRef(color)}, 0, nil)
		previous := win.SelectObject(c.dc, win.HGDIOBJ(pen))
		rc.Left += 2
		rc.Top += 2
		rc.Right -= 2
		rc.Bottom -= 2
		win.RoundRect(c.dc, rc.Left, rc.Top, rc.Right, rc.Bottom, 9, 9)
		win.SelectObject(c.dc, previous)
		win.DeleteObject(win.HGDIOBJ(pen))
	}
}

func shortName(str string) string {
	for _, r := range strings.TrimSpace(str) {
		return strings.ToUpper(string(r))
	}
	return "?"
}
