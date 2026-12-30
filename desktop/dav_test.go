package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type testDriveStream struct {
	read func(context.Context, io.Writer, int64, int64) error
}

func (testDriveStream) Size() int64 { return 10 }
func (s testDriveStream) WriteRange(ctx context.Context, w io.Writer, off, n int64) error {
	return s.read(ctx, w, off, n)
}

func TestDriveStreamRanges(t *testing.T) {
	for _, tc := range []struct {
		value              string
		code               int
		contentRange, body string
	}{
		{"", 200, "", "0123456789"},
		{"bytes=2-5", 206, "bytes 2-5/10", "2345"},
		{"bytes=8-", 206, "bytes 8-9/10", "89"},
		{"bytes=-1", 206, "bytes 9-9/10", "9"},
		{"bytes=9-50", 206, "bytes 9-9/10", "9"},
		{"bytes=10-", 416, "bytes */10", ""},
		{"bytes=-0", 416, "bytes */10", ""},
		{"bytes=3-2", 416, "bytes */10", ""},
		{"bytes=1-2,4-5", 416, "bytes */10", ""},
		{"bytes=0-9223372036854775808", 416, "bytes */10", ""},
	} {
		h := driveStreamHandler{testDriveStream{func(_ context.Context, w io.Writer, off, n int64) error {
			if n == 0 || tc.code == 416 {
				t.Fatal("unexpected read")
			}
			_, err := io.WriteString(w, "0123456789"[off:off+n])
			return err
		}}, "127.0.0.1:1234", "/key/stream"}
		req := httptest.NewRequest("GET", h.path, nil)
		req.Host, req.RemoteAddr = h.host, "127.0.0.1:54321"
		if tc.value != "" {
			req.Header.Set("Range", tc.value)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.code || w.Body.String() != tc.body || w.Header().Get("Content-Range") != tc.contentRange {
			t.Errorf("%s: %d %v %q", tc.value, w.Code, w.Header(), w.Body.String())
		}
	}
}

func TestDriveStreamAccess(t *testing.T) {
	h := driveStreamHandler{testDriveStream{}, "127.0.0.1:1234", "/key/stream"}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Host = "example.org" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:2828" },
		func(r *http.Request) { r.RequestURI = "/bad/stream" },
		func(r *http.Request) { r.RequestURI += "?url=http://example.org" },
		func(r *http.Request) { r.RequestURI = "http://" + r.Host + r.RequestURI },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.Header.Set("Referer", "http://example.org") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "none") },
		func(r *http.Request) { r.Method = "PUT" },
		func(r *http.Request) { r.Header["Range"] = []string{"bytes=0-", "bytes=1-"} },
	} {
		req := httptest.NewRequest("GET", h.path, nil)
		req.Host, req.RemoteAddr = h.host, "127.0.0.1:54321"
		mutate(req)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code < 400 || w.Header().Get("Location") != "" || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal(w.Code, w.Header())
		}
	}
}

func TestDriveStreamLifetime(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	stopped := make(chan struct{})
	drive := testDriveStream{func(ctx context.Context, w io.Writer, off, n int64) error {
		defer close(stopped)
		if _, err := io.WriteString(w, "01"); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	go func() {
		err := serveDriveStream(ctx, drive, time.Minute, writer)
		writer.CloseWithError(err)
		done <- err
	}()
	var info struct{ URL string }
	if err := json.NewDecoder(reader).Decode(&info); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(info.URL)
	if err != nil || u.Hostname() != "127.0.0.1" || len(u.Path) != 51 || !strings.HasSuffix(u.Path, "/stream") {
		t.Fatal("bad stream URL")
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	head, err := client.Head(info.URL)
	if err != nil {
		t.Fatal(err)
	}
	head.Body.Close()
	if head.ContentLength != 10 || head.Header.Get("Cache-Control") != "no-store" {
		t.Fatal(head.Header)
	}
	res, err := client.Get(info.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	cancel()
	b, err := io.ReadAll(res.Body)
	if err == nil || string(b) != "01" {
		t.Fatal(string(b), err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not stop")
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream read did not stop")
	}
}
