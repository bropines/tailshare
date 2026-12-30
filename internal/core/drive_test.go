package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func driveFixture(t *testing.T, b []byte) *os.File {
	f, err := os.Create(filepath.Join(t.TempDir(), "file"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err = f.Write(b); err != nil {
		t.Fatal(err)
	}
	return f
}
func TestDriveDeltaAndRanges(t *testing.T) {
	ctx := context.Background()
	b := make([]byte, 12<<20)
	rand.New(rand.NewSource(42)).Read(b)
	src := driveFixture(t, b)
	var d *Drive
	a, _ := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			var err error
			d, err = NewDrive(ctx, src, map[string]string{"peer": c.Pin("peer")})
			if err != nil {
				t.Fatal(err)
			}
			c.Drive = d
		}
	})
	r, err := a.OpenDrive(ctx, d.ID(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	if r.Size() != int64(len(b)) || r.SHA256() != digest(b) {
		t.Fatal("index")
	}
	p := make([]byte, 500)
	off := r.parts[1].start - 25
	if n, err := r.ReadAt(p, off); err != nil || n != len(p) || !bytes.Equal(p, b[off:off+500]) {
		t.Fatal(n, err)
	}
	if n, err := r.ReadAt(p, r.Size()-2); n != 2 || err != io.EOF {
		t.Fatal(n, err)
	}
	var out bytes.Buffer
	basis := driveFixture(t, append([]byte("inserted"), b...))
	reused, err := r.Fetch(ctx, &out, basis)
	if err != nil || !bytes.Equal(out.Bytes(), b) || reused < 6<<20 {
		t.Fatal(reused, err)
	}
	t.Logf("reused %d of %d after insertion", reused, len(b))
	cache := r.CachedReader()
	if _, err := cache.ReadAtContext(ctx, p, 0); err != nil {
		t.Fatal(err)
	}
	src.WriteAt([]byte{b[0] ^ 255}, 0)
	if _, err := cache.ReadAtContext(ctx, p, 0); err != nil || !bytes.Equal(p, b[:len(p)]) {
		t.Fatal(err)
	}
	if _, err = r.ReadAt(p, 0); err == nil {
		t.Fatal("changed source")
	}
	if _, err = a.OpenDrive(ctx, d.ID(), "other"); !errors.Is(err, ErrUntrusted) {
		t.Fatal(err)
	}
	if _, err = a.OpenDrive(ctx, digest(nil), "peer"); err == nil {
		t.Fatal("wrong ID")
	}
	src.Close()
	if _, err = a.OpenDrive(ctx, d.ID(), "peer"); err == nil {
		t.Fatal("served closed snapshot")
	}
}
func TestDriveIndexLimits(t *testing.T) {
	for _, b := range [][]byte{nil, make([]byte, 31), make([]byte, 33), make([]byte, 68), append(make([]byte, 32), append([]byte{0, 4, 0, 0}, make([]byte, 32)...)...)} {
		if _, err := parseIndex(b, 123); err == nil {
			t.Fatal(len(b))
		}
	}
}
func BenchmarkDriveCut(b *testing.B) {
	p := make([]byte, maxExtent)
	x := gear[255]
	for i := range p {
		x = x*6364136223846793005 + 1442695040888963407
		p[i] = byte(x >> 56)
	}
	b.SetBytes(int64(len(p)))
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		for left := p; len(left) > 0; {
			left = left[cut(left):]
		}
	}
}

// A stale replica must never poison the output, including with parallel reads.
func TestDriveMirrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	data := make([]byte, 9<<20)
	rand.New(rand.NewSource(1337)).Read(data)
	cert, err := LoadIdentity(filepath.Join(t.TempDir(), "client"))
	if err != nil {
		t.Fatal(err)
	}
	pins, addrs := map[string]string{}, map[string]string{}
	var id string
	for _, peer := range []string{"stale", "good"} {
		src := driveFixture(t, data)
		acl := map[string]string{"reader": Fingerprint(cert)}
		d, err := NewDrive(ctx, src, acl)
		if err != nil {
			t.Fatal(err)
		}
		id = d.ID()
		if peer == "stale" {
			if err = src.Truncate(0); err != nil {
				t.Fatal(err)
			}
		}
		c, err := LoadIdentity(filepath.Join(t.TempDir(), "server"))
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		addrs[peer] = ln.Addr().String()
		pins[peer] = Fingerprint(c)
		engine, err := New(Config{Drive: d, Certificate: c, Event: func(Event) {}, Identify: func(context.Context, net.Conn) (string, error) { return "reader", nil }, Pin: func(p string) string { return acl[p] }, Dial: func(context.Context, string) (net.Conn, error) { return nil, ErrClosed }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { engine.Close() })
		go engine.Serve(ln)
	}
	var stale, good atomic.Int32
	client, err := New(Config{Certificate: cert, Event: func(Event) {}, Identify: func(context.Context, net.Conn) (string, error) { return "", ErrClosed }, Pin: func(p string) string { return pins[p] }, Dial: func(ctx context.Context, p string) (net.Conn, error) {
		if p == "stale" {
			stale.Add(1)
		} else {
			good.Add(1)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp4", addrs[p])
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	r, err := client.OpenDrive(ctx, id, "stale", "good")
	if err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if _, err = r.Fetch(ctx, &dst, nil); err != nil || !bytes.Equal(dst.Bytes(), data) || stale.Load() < 2 || good.Load() < 1 {
		t.Fatal(err, stale.Load(), good.Load())
	}
	dst.Reset()
	if err = r.WriteRange(ctx, &dst, 500000, 6000000); err != nil || !bytes.Equal(dst.Bytes(), data[500000:6500000]) {
		t.Fatal(err)
	}
}

func TestDriveInboxSharedBudget(t *testing.T) {
	ctx := context.Background()
	data := bytes.Repeat([]byte("d"), 1<<20)
	src := driveFixture(t, data)
	var drive *Drive
	var fail atomic.Bool
	a, _ := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 0 {
			c.MaxInboxBytes = int64(len(data))
			c.MarkFile = func(path string) error {
				if filepath.Ext(filepath.Dir(path)) != ".batch" {
					t.Error("not crash-cleanable")
				}
				cfg := Config{ReceiveDir: filepath.Dir(filepath.Dir(path))}
				if err := prepareStorage(&cfg); err != nil {
					t.Error(err)
				}
				if _, err := os.Stat(path); err != nil {
					t.Error("live staging was deleted", err)
				}
				if fail.Load() {
					return ErrFile
				}
				return nil
			}
			return
		}
		var err error
		drive, err = NewDrive(ctx, src, map[string]string{"peer": c.Pin("peer")})
		if err != nil {
			t.Fatal(err)
		}
		c.Drive = drive
	})
	r, err := a.OpenDrive(ctx, drive.ID(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(a.cfg.ReceiveDir, "other.part")
	if !a.reserve(part, 1) {
		t.Fatal("reserve")
	}
	if _, err = r.SaveToInbox(ctx); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	a.release(part)
	fail.Store(true)
	if _, err = r.SaveToInbox(ctx); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(a.cfg.ReceiveDir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	fail.Store(false)
	path, err := r.SaveToInbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, data) || filepath.Ext(path) != ".bin" {
		t.Fatal(path, err)
	}
	if a.reserve(part, 1) {
		a.release(part)
		t.Fatal("inbox exceeded")
	}
}
