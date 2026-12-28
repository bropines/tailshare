//go:build ignore

// Run from the repository root with go run installer/icon.go, then regenerate
// desktop/icon_windows_*.syso. Use the same logo for Start, Setup and Explorer.
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	f, err := os.Open("installer/TailShare.png")
	check(err)
	src, err := png.Decode(f)
	check(err)
	check(f.Close())
	sizes := []int{16, 20, 24, 32, 40, 48, 64, 96, 128, 150, 256}
	var header, data bytes.Buffer
	write := func(v any) { check(binary.Write(&header, binary.LittleEndian, v)) }
	write([3]uint16{0, 1, uint16(len(sizes))})
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	for _, n := range sizes {
		icon := image.NewRGBA(image.Rect(0, 0, n, n))
		// Average premultiplied samples across the pixel on transparent edges.
		for y := 0; y < n; y++ {
			for x := 0; x < n; x++ {
				var r, g, b, a uint32
				for j := 0; j < 12; j++ {
					for i := 0; i < 12; i++ {
						cr, cg, cb, ca := src.At((24*x+2*i+1)*w/(24*n), (24*y+2*j+1)*h/(24*n)).RGBA()
						r += cr
						g += cg
						b += cb
						a += ca
					}
				}
				const scale = 144 * 257
				icon.SetRGBA(x, y, color.RGBA{uint8(r / scale), uint8(g / scale), uint8(b / scale), uint8(a / scale)})
			}
		}
		start := data.Len()
		check(png.Encode(&data, icon))
		write([4]byte{byte(n), byte(n), 0, 0})
		write([2]uint16{1, 32})
		write([2]uint32{uint32(data.Len() - start), uint32(6 + 16*len(sizes) + start)})
	}
	check(os.WriteFile("installer/TailShare.ico", append(header.Bytes(), data.Bytes()...), 0644))
}
