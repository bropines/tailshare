package main

import (
	"context"
	"encoding/xml"
	"github.com/bropines/tailshare"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCatalogDAV(t *testing.T) {
	h := newCatalogDAV("127.0.0.1:1234", "/secret/", []tailshare.DriveEntry{{Name: "tree/a & b", Size: 10, ID: "abcdef"}})
	opened := 0
	h.open = func(ctx context.Context, id string) (driveStream, func(), error) {
		opened++
		return testDriveStream{func(ctx context.Context, w io.Writer, off, n int64) error {
			_, err := io.WriteString(w, "0123456789"[off:off+n])
			return err
		}}, func() {}, nil
	}
	for _, c := range []struct {
		method, path, key, value string
		code                     int
	}{
		{"PROPFIND", "/secret/", "Depth", "1", 207},
		{"PROPFIND", "/secret/tree/", "Depth", "1", 207},
		{"PROPFIND", "/secret/tree/", "Depth", "infinity", 403},
		{"PUT", "/secret/tree", "", "", 405},
		{"DELETE", "/secret/tree", "", "", 405},
		{"GET", "/secret/tree/../x", "", "", 404},
		{"GET", "/secret/tree/a%20&%20b", "Origin", "https://example.org", 403},
		{"GET", "/bad/tree/a%20&%20b", "", "", 404},
		{"GET", "/secret/tree/a%20&%20b", "Range", "bytes=1-3", 206},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		req.Host = h.host
		req.RemoteAddr = "127.0.0.1:8888"
		if c.key != "" {
			req.Header.Set(c.key, c.value)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.code {
			t.Fatal(c, w.Code)
		}
		if c.code == 207 {
			var reply struct {
				Entries []struct {
					Href string `xml:"href"`
				} `xml:"response"`
			}
			if err := xml.Unmarshal(w.Body.Bytes(), &reply); err != nil || len(reply.Entries) != 2 || !strings.HasPrefix(reply.Entries[1].Href, "/secret/tree/") {
				t.Fatal(err, w.Body.String())
			}
		}
		if c.code == 206 && w.Body.String() != "123" {
			t.Fatal(w.Body.String())
		}
	}
	for tag, code := range map[string]int{`"abcdef"`: 206, `"older"`: 200, `W/"abcdef"`: 200} {
		req := httptest.NewRequest("GET", "/secret/tree/a%20&%20b", nil)
		req.Host = h.host
		req.RemoteAddr = "127.0.0.1:8888"
		req.Header.Set("Range", "bytes=1-3")
		req.Header.Set("If-Range", tag)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != code || w.Header().Get("ETag") != `"abcdef"` {
			t.Fatal(tag, w.Code, w.Header())
		}
	}
	if opened != 4 {
		t.Fatal(opened)
	}
}
