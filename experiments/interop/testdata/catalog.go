// Built with catalog_current.go or catalog_legacy.go.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	ts "github.com/bropines/tailshare"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	role, dir := os.Args[1], os.Args[2]
	cert, err := ts.LoadIdentity(filepath.Join(dir, "identity.pem"))
	must(err)
	if role == "identity" {
		fmt.Println(ts.Fingerprint(cert))
		return
	}
	pin := os.Args[3]
	e, err := ts.New(ts.Config{
		Certificate: cert, ReceiveDir: filepath.Join(dir, "inbox"),
		Pin: func(peer string) string {
			if peer == "fixture" {
				return pin
			}
			return ""
		},
		Dial: func(ctx context.Context, peer string) (net.Conn, error) {
			if role != "read" || peer != "fixture" {
				return nil, net.ErrClosed
			}
			host, _, err := net.SplitHostPort(os.Args[4])
			if err != nil || host != "127.0.0.1" {
				return nil, net.ErrClosed
			}
			return new(net.Dialer).DialContext(ctx, "tcp4", os.Args[4])
		},
		Identify: func(_ context.Context, c net.Conn) (string, error) {
			if addr, ok := c.RemoteAddr().(*net.TCPAddr); ok && addr.IP.IsLoopback() {
				return "fixture", nil
			}
			return "", net.ErrClosed
		},
		Event: func(ts.Event) {},
	})
	must(err)
	defer e.Close()
	data := []byte("catalog interoperability")
	if role == "publish" {
		path := filepath.Join(dir, "item")
		must(os.WriteFile(path, data, 0600))
		publish(ctx, e, pin, []ts.Item{{Name: "item", Path: path}})
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		must(err)
		go e.Serve(ln)
		fmt.Println(ln.Addr(), ts.Fingerprint(cert))
		_, err = io.Copy(io.Discard, os.Stdin)
		must(err)
		return
	}
	entry, timed := list(ctx, e)
	if entry.Name != "item" || entry.Size != int64(len(data)) || entry.Dir {
		panic("catalog mismatch")
	}
	remote, err := e.OpenDrive(ctx, entry.ID, "fixture")
	must(err)
	var dst bytes.Buffer
	_, err = remote.Fetch(ctx, &dst, nil)
	must(err)
	if !bytes.Equal(dst.Bytes(), data) {
		panic("content mismatch")
	}
	if timed {
		fmt.Println("timed")
	} else {
		fmt.Println("legacy")
	}
}
