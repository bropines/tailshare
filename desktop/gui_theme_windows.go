//go:build legacy_gui

package main

import (
	"math"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const darkCard = 0x313236

func (g *desktopWindow) applyTheme() {
	dark := false
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err == nil {
		value, _, e := key.GetIntegerValue("AppsUseLightTheme")
		dark = e == nil && value == 0
		key.Close()
	}
	if g.editBrush != 0 && g.dark == dark {
		return
	}
	g.dark = dark
	g.dropCorners()
	if g.editBrush != 0 {
		win.DeleteObject(win.HGDIOBJ(g.editBrush))
	}
	g.editBrush = win.CreateBrushIndirect(&win.LOGBRUSH{LbColor: colorRef(g.fillColor(fieldBase))})
	var enabled int32
	theme := "Explorer"
	if dark {
		enabled = 1
		theme = "DarkMode_Explorer"
	}
	for _, h := range g.editControls() {
		win.SetWindowTheme(h, wide(theme), nil)
		win.InvalidateRect(h, nil, true)
	}
	set := windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	if set.Find() == nil {
		// DWMWA_USE_IMMERSIVE_DARK_MODE. Older builds used attribute 19.
		for _, attr := range []uintptr{20, 19} {
			result, _, _ := set.Call(uintptr(g.h), attr, uintptr(unsafe.Pointer(&enabled)), 4)
			if result == 0 {
				break
			}
		}
	}
	g.invalidate()
}

func (g *desktopWindow) fillColor(rgb int) int {
	if !g.dark {
		return rgb
	}
	switch rgb {
	case white:
		return darkCard
	case line:
		return 0x414247
	case rail2:
		return 0x38393d
	case fieldBase:
		return 0x242529
	case fieldLine:
		return 0x515359
	case rail:
		return 0x202124
	case fog:
		return 0x27282b
	case 0xe4eeff:
		return 0x443928
	case light, 0xeffaf6:
		return 0x204640
	case rose:
		return 0x4c2832
	case 0xffd9d4:
		return 0x643845
	case 0xddeeea:
		return 0x424448
	case 0xc9ebdf:
		return 0x245249
	}
	return rgb
}
func (g *desktopWindow) textColor(rgb int) int {
	if !g.dark {
		return rgb
	}
	switch rgb {
	case ink:
		return 0xf5f5f6
	case muted:
		return 0xc3c4c7
	case sea:
		return mint
	case red:
		return 0xffb8b2
	}
	return rgb
}

// A vector silhouette sampled on a 4x4 grid per pixel avoids ambiguous
// private-use glyphs when Windows falls back to another icon font.
func (c *canvas) attachment(x, y int32, folder bool) {
	size := c.px(32)
	if size <= 0 {
		return
	}
	data := make([]uint32, size*size)
	bg := c.fillColor(light)
	if folder {
		bg = c.fillColor(0xe4eeff)
	}
	for i := range data {
		var r, g, b uint32
		for sy := range 4 {
			for sx := range 4 {
				px := (float64((int32(i)%size)*4) + float64(sx) + 0.5) * 8 / float64(size)
				py := (float64((int32(i)/size)*4) + float64(sy) + 0.5) * 8 / float64(size)
				col := bg
				if folder {
					if px >= 2 && px <= 30 && py >= 5 && py <= 26 && py >= min(px-8, 9.0) {
						col = 0xb36914
					}
					if px >= 4 && px <= 28 && py >= 11 && py <= 24 {
						col = white
					}
					if px >= 2 && px <= 30 && py >= 13 && py <= 27 {
						col = 0xf5ae36
					}
				} else {
					if px >= 3 && px <= 29 && py >= 5 && py <= 27 {
						col = 0x116c61
					}
					if px >= 5 && px <= 27 && py >= 7 && py <= 25 {
						col = 0xb2e9ec
						if (px-21)*(px-21)+(py-12)*(py-12) < 8 {
							col = 0xffac20
						}
						if py > math.Abs(px-12)*1.14+13 {
							col = 0x08776c
						}
						if py > math.Abs(px-21)+17 {
							col = 0x29ab88
						}
					}
				}
				r += uint32(col >> 16)
				g += uint32(col>>8) & 255
				b += uint32(col) & 255
			}
		}
		data[i] = (r/16)<<16 | (g/16)<<8 | (b / 16)
	}
	c.drawPixels(c.px(x), c.px(y), size, data)
}
