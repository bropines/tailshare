package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/bropines/tailshare"
	"github.com/lxn/win"
)

func TestDialogPaths(t *testing.T) {
	raw := append(syscall.StringToUTF16(`C:\Downloads`), syscall.StringToUTF16("мой файл.txt")...)
	raw = append(raw, syscall.StringToUTF16("z.img")...)
	if got := dialogPaths(append(raw, 0)); !slices.Equal(got, []string{`C:\Downloads\мой файл.txt`, `C:\Downloads\z.img`}) {
		t.Errorf("%q", got)
	}
	if got := dialogPaths(raw[:len(raw)-1]); got != nil {
		t.Error("accepted unterminated path")
	}
	if got := dialogPaths(syscall.StringToUTF16(`D:\hello.jpg`)); len(got) != 1 || got[0] != `D:\hello.jpg` {
		t.Errorf("%q", got)
	}
}

// Exercise the native renderer with synthetic data and a memory DC only.
// No local API, real peers, tray, clipboard or files are used.
func TestGUIOffscreen(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	g := &desktopWindow{scale: 96, width: 938, height: 612, fonts: map[fontKey]win.HFONT{}, edit: 1, key: 2, addr: 3, quota: 4, rate: 5, streams: 6, preview: 7}
	defer g.dropFonts()
	defer g.dropCorners()
	g.session = &guiSession{id: "workstation", name: "Desktop", fp: strings.Repeat("a", 64), pins: &pinStore{pins: map[string]string{"phone": strings.Repeat("b", 64)}}}
	g.peers = []guiPeer{{"phone", "Телефон", true, true}, {"notpinned", "Tablet", false, false}}
	for i := range 10 {
		g.peers = append(g.peers, guiPeer{id: fmt.Sprint(i), name: "Device"})
	}
	g.lanIPs = []string{"192.168.9.4", "192.168.6.1", "172.16.0.4"}
	g.inbox.update(tailshare.Event{Type: "offer", ID: "test-offer", Kind: "file", Name: "document.pdf", PeerID: "phone", Total: 65536})
	g.inbox.update(tailshare.Event{Type: "received", ID: "done", Kind: "file", Name: "document.pdf", Path: `C:\inbox\opaque`})
	g.icon.HIcon = makeDesktopIcon()
	if g.icon.HIcon == 0 {
		t.Fatal("icon")
	}
	defer win.DestroyIcon(g.icon.HIcon)
	dc := win.CreateCompatibleDC(0)
	defer win.DeleteDC(dc)
	bmp := bitmap(1920, 1280, nil)
	if dc == 0 || bmp == 0 {
		t.Fatal("memory DC")
	}
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	old := win.SelectObject(dc, win.HGDIOBJ(bmp))
	defer win.SelectObject(dc, old)
	win.SelectObject(dc, win.GetStockObject(8))
	win.SetBkMode(dc, win.TRANSPARENT)
	for _, scale := range []int32{79, 96, 120, 144, 192} {
		g.scale = scale
		g.dark = scale == 96 || scale == 192
		g.variable = true
		for _, page := range []int{pageSend, pagePair, pageNetwork, pageSettings, pageInbox, pageSend} {
			g.page = page
			g.actions = nil
			c := canvas{g, dc, map[win.HWND]win.RECT{}}
			c.render()
			if len(g.actions) == 0 {
				t.Fatal("no actions")
			}
			for i, a := range g.actions {
				for _, prev := range g.actions[:i] {
					if max(a.rect.Left, prev.rect.Left) < min(a.rect.Right, prev.rect.Right) && max(a.rect.Top, prev.rect.Top) < min(a.rect.Bottom, prev.rect.Bottom) {
						t.Errorf("overlapping %q / %q at %d dpi", a.key, prev.key, scale)
					}
				}
				if a.rect.Left < 0 || a.rect.Top < 0 || a.rect.Right > g.px(g.width) || a.rect.Bottom > g.px(g.height) {
					t.Errorf("action %q out of bounds at %d dpi", a.key, scale)
				}
			}
			if page == pageSettings {
				var bottom int32
				for _, field := range []win.HWND{g.quota, g.rate, g.streams} {
					r, ok := c.edits[field]
					if !ok || r.Top <= bottom || r.Left < 0 || r.Right > g.px(g.width) || r.Bottom >= g.px(g.height-65) {
						t.Errorf("missing or overlapping limit field %d at %d dpi: %v", field, scale, r)
					}
					bottom = r.Bottom
				}
				for _, a := range g.actions {
					if a.key == "saveLimits" && (a.rect.Top <= bottom || a.rect.Bottom >= g.px(g.height-65)) {
						t.Errorf("save action overlaps fields or footer at %d dpi", scale)
					}
				}
			} else if _, ok := c.edits[g.streams]; ok {
				t.Errorf("stream field visible on page %d", page)
			}
			if page == pagePair && len(g.qr) == 0 {
				t.Error("no QR drawn")
			}
			if page == pageSend && g.peer != "" && c.edits[g.edit].Right == 0 {
				t.Error("missing composer")
			}
			if page == pageSend && g.peer != "" {
				has := func(key string) bool {
					return slices.ContainsFunc(g.actions, func(a windowAction) bool { return a.key == key })
				}
				if !has("draft") || !has("send") {
					t.Fatal("missing standalone actions")
				}
				g.attachDraft = true
				g.actions = nil
				c.render()
				if !has("draft") || has("send") || has("pasteImage") || !has("attachment\ue8a5") || !has("attachment\ue8b7") {
					t.Fatal("invalid bundle actions")
				}
				g.attachDraft = false
				g.selection = []string{`C:\work\photos`, `C:\work\note.md`}
				for _, id := range []string{"", "notpinned", "phone"} {
					g.peer = id
					g.actions = nil
					c.edits = map[win.HWND]win.RECT{}
					c.render()
					if !has("clearSelection") || has("confirmSelection") != (id == "phone") || has("send") || has("draft") || c.edits[g.preview].Right == 0 || c.edits[g.edit].Right != 0 {
						t.Fatalf("invalid Explorer preview for %q", id)
					}
				}
				g.selection = nil
				for _, d := range []*sharedDraft{{Kind: "text", Value: "one\ntwo"}, {Kind: "link", Value: "https://example.org"}} {
					g.sharedDraft = d
					for _, id := range []string{"", "notpinned", "phone"} {
						g.peer = id
						g.actions = nil
						c.edits = map[win.HWND]win.RECT{}
						c.render()
						if !has("clearSelection") || has("confirmSelection") != (id == "phone") || has("send") || has("draft") || c.edits[g.preview].Right == 0 || c.edits[g.edit].Right != 0 {
							t.Fatal("draft exposed wrong actions", id)
						}
					}
				}
				g.sharedDraft = nil
			}
			if page == pageInbox {
				if slices.ContainsFunc(g.actions, func(a windowAction) bool { return strings.HasPrefix(a.key, "copyPath") }) {
					t.Error("offered path exposed before receipt")
				}
				g.inIndex = 1
				g.actions = nil
				c.render()
				var right int32
				for _, key := range []string{"exportdone", "folderdone", "copyPathdone"} {
					idx := slices.IndexFunc(g.actions, func(a windowAction) bool { return a.key == key })
					if idx < 0 {
						t.Fatalf("missing action %s", key)
					}
					r := g.actions[idx].rect
					if r.Left <= right || r.Right > g.px(g.width-28) || r.Bottom >= g.px(g.height-65) {
						t.Errorf("overlapping or clipped %s at %d dpi: %v", key, scale, r)
					}
					right = r.Right
				}
				g.inIndex = 0
			}
			g.peer = "phone"
		}
	}
}

func TestGUIContrast(t *testing.T) {
	lum := func(rgb int) float64 {
		channel := func(v int) float64 {
			c := float64(v&255) / 255
			if c <= 0.04045 {
				return c / 12.92
			}
			return math.Pow((c+0.055)/1.055, 2.4)
		}
		return .2126*channel(rgb>>16) + .7152*channel(rgb>>8) + .0722*channel(rgb)
	}
	for _, dark := range []bool{false, true} {
		g := &desktopWindow{dark: dark}
		for _, pair := range [][2]int{{ink, white}, {muted, white}, {muted, fog}, {sea, white}, {sea, light}, {white, sea}, {red, rose}, {ink, rail2}, {muted, rail}, {muted, rail2}, {ink, fieldBase}, {0x082b26, mint}, {0x082b26, 0x54cbb5}, {ink, fog}, {sea, fog}} {
			a, b := lum(g.textColor(pair[0])), lum(g.fillColor(pair[1]))
			if (max(a, b)+.05)/(min(a, b)+.05) < 4.5 {
				t.Errorf("low contrast %x / %x dark=%v", pair[0], pair[1], dark)
			}
		}
	}
}

func TestClipboardDIB(t *testing.T) {
	b := make([]byte, 48)
	b[0], b[4], b[8], b[12], b[14] = 40, 1, 2, 1, 24
	b[40], b[46] = 255, 255
	im, err := decodeDIB(b)
	if err != nil || im.NRGBAAt(0, 0).R != 255 || im.NRGBAAt(0, 1).B != 255 {
		t.Fatal("DIB not decoded", err)
	}
	if _, err = decodeDIB(b[:47]); err == nil {
		t.Fatal("short DIB accepted")
	}
	b[7] = 127
	if _, err = decodeDIB(b); err == nil {
		t.Fatal("huge DIB accepted")
	}
}

func TestAppPaths(t *testing.T) {
	for _, p := range []string{"cmd.exe", "C:/temp/file.cmd", "//host/share/file.exe", "C:/abc:stream.exe"} {
		if checkExecutable(p) == nil {
			t.Fatal("unsafe app path", p)
		}
	}
}

func TestExportMark(t *testing.T) {
	src := filepath.Join(t.TempDir(), "local")
	if err := os.WriteFile(src, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "new")
	if err := export(src, dst); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst + ":Zone.Identifier")
	if err != nil || !strings.Contains(string(data), "ZoneId=3") {
		t.Fatal("missing internet zone", err)
	}
}

func TestGUIAttachmentDraft(t *testing.T) {
	if parts, label, err := attachmentDraft(false, "private"); err != nil || parts != nil || label != "" {
		t.Fatal("draft attached implicitly")
	}
	for _, bad := range []string{"", "  \n", "bad\x00draft", strings.Repeat("я", 32769)} {
		if parts, label, err := attachmentDraft(true, bad); err == nil || parts != nil || label != "" {
			t.Fatal("invalid draft")
		}
	}
	for _, tc := range []struct{ value, kind string }{
		{"https://example.test/x", "link"},
		{"tg://resolve?domain=example", "link"},
		{"file:///local", "text"},
		{"  Тест\nстрока  ", "text"},
		{strings.Repeat("я", 32768), "text"},
	} {
		parts, label, err := attachmentDraft(true, tc.value)
		if err != nil || len(parts) != 1 || parts[0].Kind != tc.kind || parts[0].Value != tc.value || label == "" || len([]rune(label)) > 175 {
			t.Fatal(tc.kind, err)
		}
	}
}

func TestGUIBundleSelection(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "note.md")
	if err := os.WriteFile(file, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	parts, _, err := attachmentDraft(true, "https://example.test/attached")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, dir} {
		j, err := gatherBundle("phone", []string{path}, parts)
		if err != nil {
			t.Fatal(err)
		}
		if j.cmd != "files" || j.id != "phone" || len(j.parts) != 1 || j.parts[0].value != path || !slices.Equal(j.inline, parts) {
			t.Fatal("unexpected bundle")
		}
		if err := j.withManifest(t.Context(), func(items []tailshare.Item) error {
			if !slices.ContainsFunc(items, func(item tailshare.Item) bool { return filepath.Base(item.Name) == "note.md" }) {
				t.Fatal("missing selected file")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
