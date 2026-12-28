package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"io"
	"runtime"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

var errImage = errors.New("Нужен PNG или 24/32-битный снимок экрана до 32 Мп")

// The clipboard owns these handles. Copy before unlocking, then promptly
// release the clipboard so large PNG conversions never stall other apps.
func imageData() ([]byte, bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !win.OpenClipboard(0) {
		return nil, false, errClip
	}
	defer win.CloseClipboard()
	name := wide("PNG")
	format, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("RegisterClipboardFormatW").Call(uintptr(unsafe.Pointer(name)))
	runtime.KeepAlive(name)
	for _, kind := range []uint32{uint32(format), win.CF_DIB} {
		if kind == 0 {
			continue
		}
		h := win.HGLOBAL(win.GetClipboardData(kind))
		if h == 0 {
			continue
		}
		size, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalSize").Call(uintptr(h))
		if size == 0 || size > 128<<20 {
			continue
		}
		ptr := win.GlobalLock(h)
		if ptr == nil {
			continue
		}
		data := bytes.Clone(unsafe.Slice((*byte)(ptr), size))
		win.GlobalUnlock(h)
		return data, kind != win.CF_DIB, nil
	}
	return nil, false, errImage
}
func clipImageJob(id string) (job, error) {
	data, isPNG, err := imageData()
	if err != nil {
		return job{}, err
	}
	return clipboardPNG(id, func(out io.Writer) error {
		if isPNG {
			// Do not leak padding bytes from the clipboard allocation after IEND.
			for pos := 8; pos+12 <= len(data); {
				n := int64(binary.BigEndian.Uint32(data[pos:]))
				if n > maxClipBytes || int64(pos+12)+n > maxClipBytes {
					break
				}
				if n == 0 && bytes.Equal(data[pos+4:pos+12], []byte("IEND\xae\x42\x60\x82")) {
					_, err := out.Write(data[:pos+12])
					return err
				}
				pos += int(n) + 12
			}
			return errImage
		}
		img, err := decodeDIB(data)
		if err != nil {
			return err
		}
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		return enc.Encode(out, img)
	})
}

// Windows CF_DIB is a packed BITMAPINFO followed by padded BGR(A) rows.
// BI_RGB uses an undefined fourth byte, so make these pixels opaque.
func decodeDIB(b []byte) (*image.NRGBA, error) {
	if len(b) < 40 {
		return nil, errImage
	}
	le := binary.LittleEndian
	off := int(le.Uint32(b))
	w, h := int(int32(le.Uint32(b[4:]))), int(int32(le.Uint32(b[8:])))
	bpp := le.Uint16(b[14:])
	if (off != 40 && off != 108 && off != 124) || le.Uint16(b[12:]) != 1 || (bpp != 24 && bpp != 32) || le.Uint32(b[16:]) != 0 || le.Uint32(b[32:]) != 0 {
		return nil, errImage
	}
	bottomUp := h > 0
	if !bottomUp {
		h = -h
	}
	if w <= 0 || h <= 0 || w > 32768 || h > 32768 || w*h > 32<<20 {
		return nil, errImage
	}
	step := int(bpp / 8)
	stride := (w*step + 3) &^ 3
	if len(b) < off+stride*h {
		return nil, errImage
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		sy := y
		if bottomUp {
			sy = h - 1 - y
		}
		src, dst := b[off+stride*sy:], img.Pix[y*img.Stride:]
		for x := range w {
			i, j := x*step, x*4
			dst[j], dst[j+1], dst[j+2], dst[j+3] = src[i+2], src[i+1], src[i], 255
		}
	}
	return img, nil
}
