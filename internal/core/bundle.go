package core

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Part is a small, in-memory attachment. Files remain host-provided Items.
// Content is delivered as ordinary files, including on earlier v2 receivers.
type Part struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// ValidateParts rejects malformed attachments before touching any local paths.
func ValidateParts(parts []Part) error {
	if len(parts) == 0 || len(parts) > 128 {
		return ErrProtocol
	}
	total := 0
	for _, p := range parts {
		if !validText(p.Value) {
			return ErrProtocol
		}
		total += len(p.Value)
		if total > 1<<20 {
			return ErrProtocol
		}
		if _, _, err := p.format(); err != nil {
			return err
		}
	}
	return nil
}

func (p Part) format() (string, string, error) {
	switch p.Kind {
	case "text":
		return "txt", "text/plain", nil
	case "link":
		if !validLink(p.Value) {
			return "", "", ErrLink
		}
		return "txt", "text/plain", nil
	case "markdown":
		return "md", "text/markdown", nil
	case "html":
		// Keep the source inert even if the host offers to open .html in a browser.
		return "html.txt", "text/plain", nil
	case "contact", "event":
		tag, ext, typ := "VCARD", "vcf", "text/vcard"
		if p.Kind == "event" {
			tag, ext, typ = "VCALENDAR", "ics", "text/calendar"
		}
		value := strings.ReplaceAll(strings.TrimSuffix(strings.TrimSuffix(p.Value, "\n"), "\r"), "\r\n", "\n")
		if strings.HasPrefix(value, "BEGIN:"+tag+"\n") && strings.HasSuffix(value, "\nEND:"+tag) {
			return ext, typ, nil
		}
	case "location":
		var point struct {
			Type        string
			Coordinates []*float64
		}
		if json.Unmarshal([]byte(p.Value), &point) == nil && point.Type == "Point" && len(point.Coordinates) == 2 && point.Coordinates[0] != nil && point.Coordinates[1] != nil && math.Abs(*point.Coordinates[0]) <= 180 && math.Abs(*point.Coordinates[1]) <= 90 {
			return "geojson", "application/geo+json", nil
		}
	case "tabs":
		lines := strings.Split(strings.TrimSuffix(p.Value, "\n"), "\n")
		if len(lines) > 256 {
			return "", "", ErrProtocol
		}
		for _, l := range lines {
			l = strings.TrimSuffix(l, "\r")
			if !validLink(l) || (!strings.HasPrefix(l, "https://") && !strings.HasPrefix(l, "http://")) {
				return "", "", ErrLink
			}
		}
		return "txt", "text/plain", nil
	case "position":
		var v struct {
			URL     string
			Seconds *float64
			Page    *int
		}
		if json.Unmarshal([]byte(p.Value), &v) == nil && validLink(v.URL) && (v.Seconds != nil) != (v.Page != nil) && (v.Seconds == nil || *v.Seconds >= 0) && (v.Page == nil || *v.Page >= 1) {
			return "json", "application/json", nil
		}
	}
	return "", "", ErrProtocol
}

// SendBundle sends parts and optional files under one ordinary batch offer.
// The fixed names disclose only the representation, not a title or a URL.
func (e *Engine) SendBundle(ctx context.Context, peer string, items []Item, parts []Part) error {
	if err := ValidateParts(parts); err != nil {
		return err
	}
	return e.sendBatch(ctx, peer, items, parts)
}

func (p Part) attachment(i int) (source, entry) {
	ext, media, _ := p.format()
	name := fmt.Sprintf("%03d-%s.%s", i+1, p.Kind, ext)
	en := entry{Name: name, MIME: media, Total: int64(len(p.Value)), SHA256: digest([]byte(p.Value))}
	return source{inline: p.Value, inlineHash: en.SHA256}, en
}
