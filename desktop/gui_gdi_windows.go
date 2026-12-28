//go:build legacy_gui

package main

import (
	"math"
	"strings"
	"syscall"
	"unsafe"

	"github.com/lxn/win"
)

// Colors are specified in RGB, converted to Win32 COLORREF at the drawing boundary.
const (
	ink       = 0x1b1b1b
	muted     = 0x5d5e60
	rail      = 0xf0f2f5
	rail2     = 0xe6e9ed
	sea       = 0x006d65
	seaDark   = 0x005951
	mint      = 0x70e2cc
	light     = 0xd5f3ed
	fog       = 0xf8f9fb
	white     = 0xffffff
	line      = 0xdedfe3
	fieldLine = 0xc9ccd1
	fieldBase = 0xfbfbfc
	red       = 0x9c3438
	rose      = 0xfce9e7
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
	if g.variable && family == "Segoe MDL2 Assets" {
		family = "Segoe Fluent Icons"
	}
	if family == "Segoe UI" && wt == 600 {
		family = "Segoe UI Semibold"
	}
	key := fontKey{g.px(sz), wt, family}
	if f := g.fonts[key]; f != 0 {
		return f
	}
	lf := win.LOGFONT{LfHeight: -key.size, LfWeight: wt, LfQuality: 5}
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

// Keep only tiny corner masks in memory. GDI's RoundRect has hard,
// stair-stepped edges at common display scales. AlphaBlend expects
// premultiplied BGRA, including in the transparent corner pixels.
type cornerKey struct {
	radius int32
	color  int
}

func (g *desktopWindow) dropCorners() {
	for _, bmp := range g.corners {
		win.DeleteObject(win.HGDIOBJ(bmp))
	}
	clear(g.corners)
}
func (c *canvas) cornersFor(r int32, col int) win.HBITMAP {
	key := cornerKey{r, col}
	if bmp := c.corners[key]; bmp != 0 {
		return bmp
	}
	if c.corners == nil {
		c.corners = map[cornerKey]win.HBITMAP{}
	}
	if len(c.corners) >= 80 {
		c.dropCorners()
	}
	d := 2 * r
	pixels := make([]uint32, d*d)
	for y := range r {
		for x := range r {
			coverage := max(0., min(1., float64(r)+.5-math.Hypot(float64(x)+.5, float64(y)+.5)))
			component := func(channel int) uint32 { return uint32(float64(channel&255)*coverage + .5) }
			v := component(255)<<24 | component(col>>16)<<16 | component(col>>8)<<8 | component(col)
			left, right, top, bottom := r-x-1, r+x, (r-y-1)*d, (r+y)*d
			pixels[top+left], pixels[top+right], pixels[bottom+left], pixels[bottom+right] = v, v, v, v
		}
	}
	bmp := bitmap(d, d, pixels)
	c.corners[key] = bmp
	return bmp
}
func (c *canvas) box(x, y, w, h, r int32, color int) {
	if w <= 0 || h <= 0 {
		return
	}
	if w >= 200 && h >= 86 && r >= 12 && (color == white || color == light) {
		c.box(x, y, w, h, 9, line)
		x++
		y++
		w -= 2
		h -= 2
		r = 8
	}
	color = c.fillColor(color)
	rc := c.rect(x, y, w, h)
	a, b, z, t := rc.Left, rc.Top, rc.Right, rc.Bottom
	r = min(c.px(r), (z-a)/2, (t-b)/2)
	brush := win.CreateBrushIndirect(&win.LOGBRUSH{LbColor: colorRef(color)})
	old := win.SelectObject(c.dc, win.HGDIOBJ(brush))
	defer win.DeleteObject(win.HGDIOBJ(brush))
	defer win.SelectObject(c.dc, old)
	// All paint DCs have the stock NULL_PEN selected.
	if r < 1 {
		win.Rectangle_(c.dc, a, b, z+1, t+1)
		return
	}
	bmp := c.cornersFor(r, color)
	if bmp == 0 {
		win.RoundRect(c.dc, a, b, z, t, r*2, r*2)
		return
	}
	if z-a > 2*r {
		win.Rectangle_(c.dc, a+r, b, z-r+1, t+1)
	}
	if t-b > 2*r {
		win.Rectangle_(c.dc, a, b+r, a+r+1, t-r+1)
		win.Rectangle_(c.dc, z-r, b+r, z+1, t-r+1)
	}
	src := win.CreateCompatibleDC(c.dc)
	prev := win.SelectObject(src, win.HGDIOBJ(bmp))
	blend := win.BLENDFUNCTION{SourceConstantAlpha: 255, AlphaFormat: 1}
	for i, dx := range []int32{a, z - r} {
		for j, dy := range []int32{b, t - r} {
			win.AlphaBlend(c.dc, dx, dy, r, r, src, int32(i)*r, int32(j)*r, r, r, blend)
		}
	}
	win.SelectObject(src, prev)
	win.DeleteDC(src)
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
			bg = 0xddeeea
		case rose:
			bg = 0xffd9d4
		case white, fog:
			bg = 0xddeeea
		default:
			bg = 0xc9ebdf
		}
	}
	if c.dark && (bg == sea || bg == seaDark) {
		fg = 0x082b26
		if bg == sea {
			bg = mint
		} else {
			bg = 0x54cbb5
		}
	}
	if h >= 31 && (bg == white || bg == fog) {
		c.box(x, y, w, h, 5, line)
		c.box(x+1, y+1, w-2, h-2, 4, white)
	} else {
		c.box(x, y, w, h, 5, bg)
	}
	if str == "" {
		c.symbol(x, y, w, h, 16, fg, icon)
	} else if icon != "" {
		// Center the glyph and caption together, even on a wide primary button.
		var size win.SIZE
		chars := syscall.StringToUTF16(str)
		prev := win.SelectObject(c.dc, win.HGDIOBJ(c.font(14, 400, "Segoe UI")))
		win.GetTextExtentPoint32(c.dc, &chars[0], int32(len(chars)-1), &size)
		win.SelectObject(c.dc, prev)
		inset := max(int32(6), (w-(size.CX*96/c.scale)-25)/2)
		c.symbol(x+inset, y, 18, h, 15, fg, icon)
		c.label(x+inset+25, y, w-inset-29, h, 14, fg, str)
	} else {
		c.text(x+4, y, w-8, h, 14, 400, fg, str, "Segoe UI", win.DT_CENTER)
	}
	c.action(key, x, y, w, h, run)
}
func (c *canvas) field(h win.HWND, x, y, w, height int32) {
	border := fieldLine
	focus := win.GetFocus() == h
	if focus {
		border = c.textColor(sea)
	}
	c.box(x, y, w, height, 5, fieldLine)
	c.box(x+1, y+1, w-2, height-2, 4, fieldBase)
	thickness := int32(1)
	if focus {
		thickness = 2
	}
	c.box(x+2, y+height-thickness, w-4, thickness, 1, border)
	c.edits[h] = c.rect(x+11, y+10, w-22, height-20)
}
func (c *canvas) place() {
	for _, h := range c.editControls() {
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
		for _, e := range g.editControls() {
			win.SendMessage(e, win.WM_SETFONT, 0, 0)
		}
		g.dropFonts()
		g.dropCorners()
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
