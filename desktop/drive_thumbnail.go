package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"

	"github.com/bropines/tailshare"
)

// Decode only after complete verification. The client receives a bounded,
// re-encoded image with no source metadata, animation or embedded links.
func thumbnail(ctx context.Context, r driveStream, digest string) (string, error) {
	if r.Size() < 1 || r.Size() > 16<<20 {
		return "", tailshare.ErrFile
	}
	var src bytes.Buffer
	src.Grow(int(r.Size()))
	if err := r.WriteRange(ctx, &src, 0, r.Size()); err != nil {
		return "", err
	}
	if int64(src.Len()) != r.Size() || fmt.Sprintf("%x", sha256.Sum256(src.Bytes())) != digest {
		return "", tailshare.ErrFile
	}
	header, decode := png.DecodeConfig, png.Decode
	if bytes.HasPrefix(src.Bytes(), []byte{0xff, 0xd8}) {
		header, decode = jpeg.DecodeConfig, jpeg.Decode
	}
	cfg, err := header(bytes.NewReader(src.Bytes()))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 || int64(cfg.Width)*int64(cfg.Height) > 16000000 {
		return "", tailshare.ErrFile
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	im, err := decode(&src)
	if err != nil || im.Bounds().Dx() != cfg.Width || im.Bounds().Dy() != cfg.Height {
		return "", tailshare.ErrFile
	}
	scale := max(320, cfg.Width, cfg.Height)
	w, h := max(1, cfg.Width*320/scale), max(1, cfg.Height*320/scale)
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		for x := 0; x < w; x++ {
			dst.Set(x, y, im.At((2*x+1)*cfg.Width/(2*w), (2*y+1)*cfg.Height/(2*h)))
		}
	}
	var out bytes.Buffer
	if err = png.Encode(&out, dst); err != nil {
		return "", err
	}
	if out.Len() > 512<<10 {
		return "", io.ErrShortBuffer
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}
