package main

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"github.com/makiuchi-d/gozxing"
	reader "github.com/makiuchi-d/gozxing/qrcode"
	qr "github.com/skip2/go-qrcode"
)

var stableNode = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
var errPair = errors.New("invalid TailShare pairing code")

func parsePairing(raw string) (id, fp, ip string, err error) {
	if len(raw) > 512 || !strings.HasPrefix(raw, "tailshare://pair?") || strings.Contains(raw, "#") {
		return "", "", "", errPair
	}
	q, e := url.ParseQuery(strings.TrimPrefix(raw, "tailshare://pair?"))
	if e != nil || q.Get("v") != "1" || !validPin(q.Get("fp")) {
		return "", "", "", errPair
	}
	for k, values := range q {
		if len(values) != 1 || values[0] == "" || (k != "v" && k != "id" && k != "ip" && k != "fp") {
			return "", "", "", errPair
		}
	}
	id, fp, ip = q.Get("id"), q.Get("fp"), q.Get("ip")
	if ip != "" {
		addr, e := netip.ParseAddr(ip)
		if e != nil || !addr.Is4() || !addr.IsPrivate() || id != "lan:"+ip {
			return "", "", "", errPair
		}
	} else if !stableNode.MatchString(id) {
		return "", "", "", errPair
	}
	return id, fp, ip, nil
}

func pairingMatrix(id, fp, ip string) ([][]bool, error) {
	raw := "tailshare://pair?v=1&id=" + url.QueryEscape(id) + "&fp=" + url.QueryEscape(fp)
	if ip != "" {
		raw += "&ip=" + url.QueryEscape(ip)
	}
	if _, _, _, err := parsePairing(raw); err != nil {
		return nil, err
	}
	code, err := qr.New(raw, qr.Medium)
	if err != nil {
		return nil, err
	}
	return code.Bitmap(), nil
}

func pairingPNG(id, fp, ip string) ([]byte, error) {
	modules, err := pairingMatrix(id, fp, ip)
	if err != nil {
		return nil, err
	}
	scale := 320 / len(modules)
	offset := (320 - scale*len(modules)) / 2
	dst := image.NewGray(image.Rect(0, 0, 320, 320))
	for i := range dst.Pix {
		dst.Pix[i] = 255
	}
	for y, row := range modules {
		for x, dark := range row {
			if dark {
				for dy := 0; dy < scale; dy++ {
					for dx := 0; dx < scale; dx++ {
						dst.SetGray(offset+x*scale+dx, offset+y*scale+dy, color.Gray{})
					}
				}
			}
		}
	}
	var b bytes.Buffer
	err = png.Encode(&b, dst)
	return b.Bytes(), err
}

func readPairingImage(path string) (string, error) {
	f, st, err := openChecked(path, nil)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if st.Size() > 12<<20 {
		return "", errPair
	}
	data, err := io.ReadAll(io.LimitReader(f, (12<<20)+1))
	if err != nil || len(data) > 12<<20 {
		return "", errPair
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 21 || cfg.Height < 21 || cfg.Width > 5000 || cfg.Height > 5000 || cfg.Width*cfg.Height > 12_000_000 {
		return "", errPair
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	bitmap, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return "", err
	}
	r, err := reader.NewQRCodeReader().Decode(bitmap, map[gozxing.DecodeHintType]interface{}{gozxing.DecodeHintType_TRY_HARDER: true})
	if err != nil {
		r, err = reader.NewQRCodeReader().Decode(bitmap, map[gozxing.DecodeHintType]interface{}{gozxing.DecodeHintType_PURE_BARCODE: true})
	}
	if err != nil {
		return "", err
	}
	raw := r.GetText()
	if _, _, _, err = parsePairing(raw); err != nil {
		return "", err
	}
	return raw, nil
}
