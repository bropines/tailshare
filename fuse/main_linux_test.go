package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

const prefix = "/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/"

func pipe(raw string) *bufio.Reader {
	return bufio.NewReader(strings.NewReader(fmt.Sprintf("{\"url\":%q,\"ttl\":\"1h\"}\n", raw)))
}
func testBridge(t *testing.T, handler http.HandlerFunc) *bridge {
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	b, cancel, err := connect(t.Context(), pipe(srv.URL+prefix))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cancel)
	t.Cleanup(b.client.CloseIdleConnections)
	if b.client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("proxy enabled")
	}
	return b
}
func TestRejectEndpoint(t *testing.T) {
	for _, s := range []string{"http://localhost:80", "https://127.0.0.1:80", "http://127.0.0.1:99999", "http://127.0.0.1:0", "http://127.0.0.1:80/..", "http://127.0.0.1:80?", "http://127.0.0.1:80@host", "http://127.0.0.1:80#"} {
		if _, cancel, err := connect(t.Context(), pipe(s+prefix)); err != errBridge {
			if cancel != nil {
				cancel()
			}
			t.Fatal("accepted invalid bridge or leaked error")
		}
	}
}

func prop(path string, dir bool) string {
	content := "<D:resourcetype/><D:getcontentlength>8</D:getcontentlength>"
	if dir {
		content = "<D:resourcetype><D:collection/></D:resourcetype>"
	}
	return "<D:response><D:href>" + prefix + path + "</D:href><D:propstat><D:prop>" + content + "</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>"
}
func listing(w http.ResponseWriter, items string) {
	w.WriteHeader(207)
	fmt.Fprint(w, `<D:multistatus xmlns:D="DAV:">`+items+"</D:multistatus>")
}

func TestSnapshot(t *testing.T) {
	var calls atomic.Int32
	b := testBridge(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == "PROPFIND" && r.Header.Get("Depth") == "1" {
			switch r.URL.Path {
			case prefix:
				listing(w, prop("", true)+prop("sub/", true))
				return
			case prefix + "sub/":
				listing(w, prop("sub/", true)+prop("sub/a%20%23%25", false))
				return
			}
		}
		if r.Method != "GET" || r.URL.Path != prefix+"sub/a #%" || r.Header.Get("Range") != "bytes=5-7" {
			t.Error("unexpected request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Range", "bytes 5-7/8")
		w.Header().Set("Content-Length", "3")
		w.WriteHeader(206)
		fmt.Fprint(w, "xyz")
	})
	root := &node{entry: entry{dir: true}, dav: b}
	fs.NewNodeFS(root, &fs.Options{})
	stream, errno := root.Readdir(t.Context())
	if errno != 0 || !stream.HasNext() {
		t.Fatal(errno)
	}
	defer stream.Close()
	item, errno := stream.Next()
	if errno != 0 || item.Name != "sub" || item.Mode != syscall.S_IFDIR|0500 {
		t.Fatal("bad directory")
	}
	var out fuse.EntryOut
	sub, errno := root.Lookup(t.Context(), "sub", &out)
	if errno != 0 {
		t.Fatal(errno)
	}
	inode, errno := sub.Operations().(*node).Lookup(t.Context(), "a #%", &out)
	if errno != 0 || out.Size != 8 || out.Mode != syscall.S_IFREG|0400 || calls.Load() != 2 {
		t.Fatal("incorrect metadata or eager fetch")
	}
	file := inode.Operations().(*node)
	for _, flags := range []uint32{syscall.O_WRONLY, syscall.O_RDWR, syscall.O_TRUNC, syscall.O_APPEND, syscall.O_CREAT} {
		if _, _, errno := file.Open(t.Context(), flags); errno != syscall.EROFS {
			t.Fatal("writable")
		}
	}
	if _, flags, errno := file.Open(t.Context(), 0); errno != 0 || flags != fuse.FOPEN_DIRECT_IO {
		t.Fatal("open")
	}
	buf := make([]byte, 16)
	result, errno := file.Read(t.Context(), nil, buf, 5)
	if errno != 0 || result.Size() != 3 || string(buf[:3]) != "xyz" {
		t.Fatal("range")
	}
	result, errno = file.Read(t.Context(), nil, buf, 8)
	if errno != 0 || result.Size() != 0 || calls.Load() != 3 {
		t.Fatal("EOF")
	}
}
func TestRejectUnsafePaths(t *testing.T) {
	for _, path := range []string{"..", "%2E", "%00", "x%2Fy", "%5C", "x/", "%ff"} {
		b := testBridge(t, func(w http.ResponseWriter, _ *http.Request) { listing(w, prop("", true)+prop(path, false)) })
		if _, err := b.list(t.Context(), ""); err != errBridge {
			t.Error("invalid child accepted")
		}
	}
}

func TestBadContent(t *testing.T) {
	for _, status := range []int{302, 200, 206, 503} {
		var calls atomic.Int32
		b := testBridge(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Location", "/other")
			w.Header().Set("Content-Length", "3")
			w.Header().Set("Content-Range", "bytes 0-2/8")
			w.WriteHeader(status)
			fmt.Fprint(w, "xy")
		})
		if n, err := b.read(t.Context(), entry{path: "a", size: 8}, make([]byte, 3), 0); n != 0 || err != errBridge || calls.Load() != 1 {
			t.Error("unsafe response")
		}
	}
}
func TestExpired(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b := bridge{life: ctx}
	if _, err := b.read(t.Context(), entry{size: 8}, make([]byte, 2), 0); err != errBridge {
		t.Fatal("expired")
	}
}
func TestPrivateMountDir(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := mountDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("unsafe dir")
	}
	if err := os.Symlink(dir, parent+"/link"); err != nil {
		t.Fatal(err)
	}
	if _, err := mountDir(parent + "/link"); err == nil {
		t.Fatal("accepted symlink")
	}
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := mountDir(parent); err == nil {
		t.Fatal("accepted shared directory")
	}
}

func TestInterruptedRequests(t *testing.T) {
	b := testBridge(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	dir := &node{entry: entry{dir: true}, dav: b}
	file := &node{entry: entry{path: "a", size: 1}, dav: b}
	cancel := make(chan struct{})
	close(cancel)
	for _, tc := range []struct {
		ctx  context.Context
		want syscall.Errno
	}{
		{&fuse.Context{Cancel: cancel}, syscall.EINTR},
		{t.Context(), syscall.EIO},
	} {
		if _, got := file.Read(tc.ctx, nil, make([]byte, 1), 0); got != tc.want {
			t.Errorf("Read: got %v, want %v", got, tc.want)
		}
		if _, got := dir.Readdir(tc.ctx); got != tc.want {
			t.Errorf("Readdir: got %v, want %v", got, tc.want)
		}
		if _, got := dir.Lookup(tc.ctx, "a", &fuse.EntryOut{}); got != tc.want {
			t.Errorf("Lookup: got %v, want %v", got, tc.want)
		}
	}
}
