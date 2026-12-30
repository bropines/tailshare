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
	"testing"
)

type tinyImage []byte

func (b tinyImage) Size() int64 { return int64(len(b)) }
func (b tinyImage) WriteRange(_ context.Context, w io.Writer, off, n int64) error {
	_, err := w.Write(b[off : off+n])
	return err
}
func TestDriveThumbnail(t *testing.T) {
	for _, format := range []string{"jpeg", "png", "bad", "wide"} {
		var buf bytes.Buffer
		im := image.NewNRGBA(image.Rect(0, 0, 800, 400))
		switch format {
		case "jpeg":
			jpeg.Encode(&buf, im, nil)
		case "png":
			png.Encode(&buf, im)
		case "wide":
			png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 16385, 1)))
		default:
			buf.WriteString("malformed")
		}
		data := tinyImage(buf.Bytes())
		if _, err := thumbnail(t.Context(), data, "wrong"); err == nil {
			t.Fatal("ignored digest")
		}
		encoded, err := thumbnail(t.Context(), data, fmt.Sprintf("%x", sha256.Sum256(data)))
		if format == "bad" || format == "wide" {
			if err == nil {
				t.Fatal(format)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !validWebThumbnail(encoded) {
			t.Fatal("web rejected backend output")
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil || cfg.Width != 320 || cfg.Height != 160 {
			t.Fatal(err, cfg)
		}
	}
}
