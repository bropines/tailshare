//go:build linux || darwin || windows

package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func testPath(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("test-%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	dir, err := os.MkdirTemp("", "ts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func TestLocalRoundTrip(t *testing.T) {
	path := testPath(t)
	l, err := NewListener(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if other, err := NewListener(path); err == nil {
		other.Close()
		t.Fatal("second listener")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	done := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			defer c.Close()
			c.SetDeadline(deadline)
			_, err = io.CopyN(c, c, 2)
		}
		done <- err
	}()
	c, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(deadline)
	if _, err = c.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	var got [2]byte
	if _, err = io.ReadFull(c, got[:]); err != nil || string(got[:]) != "ok" {
		t.Fatal(got, err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if _, err = os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("leaked socket", err)
		}
	}
}

func TestDialCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c, err := Dial(ctx, testPath(t)); !errors.Is(err, context.Canceled) || c != nil {
		t.Fatal("cancel", err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if peerAllowed(a, true) || peerAllowed(b, false) {
		t.Fatal("accepted unverifiable peer")
	}
}
