package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// Sever the real TLS socket partway through the second block.
type driveBreak struct {
	net.Conn
	n int64
}

func (c *driveBreak) Write(b []byte) (int, error) {
	if c.n <= 0 {
		c.Close()
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Write(b)
	c.n -= int64(n)
	return n, err
}

func TestDriveResumeWire(t *testing.T) {
	for _, mode := range []string{"resume", "damaged", "discard", "conflict", "denied"} {
		t.Run(mode, func(t *testing.T) {
			a, b, g := driveWriterPair(t, allowDriveWrite)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			g.ResumeDir = t.TempDir()
			if err := os.Chmod(g.ResumeDir, 0700); err != nil {
				t.Fatal(err)
			}
			var approvals atomic.Int32
			g.Approve = func(_ context.Context, o DriveWriteOffer) bool {
				n := approvals.Add(1)
				return n == 1 || mode != "denied" && o.Discard == (mode == "discard")
			}
			if err := b.GrantDriveWrites(ctx, g); err != nil {
				t.Fatal(err)
			}
			data := bytes.Repeat([]byte{9}, int(2*chunkSize+17))
			f := driveFixture(t, data)
			dial := a.cfg.Dial
			a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				c, err := dial(ctx, id)
				return &driveBreak{c, chunkSize + (1 << 20)}, err
			}
			if _, err := a.WriteDriveResumable(ctx, "peer", "Docs", "x", "", f); err == nil {
				t.Fatal("expected interrupted upload")
			}
			for {
				b.mu.Lock()
				active := b.writeActive
				b.mu.Unlock()
				if !active {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(time.Millisecond):
				}
			}
			b.Close()
			parts, err := ListPartials(g.ResumeDir)
			if err != nil || len(parts) != 1 || parts[0].Done != chunkSize {
				t.Fatal(parts, err)
			}
			dst := filepath.Join(g.Dir, "x")
			if _, err = os.Stat(dst); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if mode == "damaged" {
				path := filepath.Join(g.ResumeDir, "."+parts[0].Key+".pieces")
				part, err := os.OpenFile(path, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = part.WriteAt([]byte{7}, 0); err != nil {
					t.Fatal(err)
				}
				part.Close()
			}
			if mode == "conflict" {
				if err = os.WriteFile(dst, []byte("edited"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			receiver, err := New(b.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer receiver.Close()
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			go receiver.Serve(ln)
			if err = receiver.GrantDriveWrites(ctx, g); err != nil {
				t.Fatal(err)
			}
			var wire atomic.Int64
			a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				c, err := new(net.Dialer).DialContext(ctx, "tcp4", ln.Addr().String())
				return countedWire{c, &wire}, err
			}
			var sum string
			if mode == "discard" {
				err = a.DiscardDriveUpload(ctx, "peer", "Docs", "x", "", f)
			} else {
				sum, err = a.WriteDriveResumable(ctx, "peer", "Docs", "x", "", f)
			}
			receiver.Close()
			if approvals.Load() != 2 {
				t.Fatal(approvals.Load())
			}
			got, statErr := os.ReadFile(dst)
			parts, listErr := ListPartials(g.ResumeDir)
			if listErr != nil {
				t.Fatal(listErr)
			}
			switch mode {
			case "discard":
				if err != nil || len(parts) != 0 || !os.IsNotExist(statErr) {
					t.Fatal(err, parts, statErr)
				}
			case "denied":
				if !errors.Is(err, ErrRejected) || len(parts) != 1 || !os.IsNotExist(statErr) {
					t.Fatal(err, parts, statErr)
				}
			case "conflict":
				if !errors.Is(err, ErrDriveConflict) || string(got) != "edited" || wire.Load() >= 128<<10 || len(parts) != 1 || parts[0].Done != chunkSize {
					t.Fatal(err, statErr, wire.Load(), parts)
				}
			default:
				if err != nil || !bytes.Equal(got, data) || sum != digest(data) || len(parts) != 0 {
					t.Fatal(err, statErr, len(got), parts)
				}
				if mode == "resume" && (wire.Load() < chunkSize || wire.Load() > chunkSize+(1<<20)) {
					t.Fatal("wrong retransmitted size", wire.Load())
				}
				if mode == "damaged" && wire.Load() < int64(len(data)) {
					t.Fatal("corrupt prefix reused")
				}
			}
			t.Log("second call wire bytes", wire.Load())
		})
	}
}

func TestDriveResumeOptIn(t *testing.T) {
	a, b, g := driveWriterPair(t, allowDriveWrite)
	ctx := t.Context()
	g.ResumeDir = g.Dir
	if err := b.GrantDriveWrites(ctx, g); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	g.ResumeDir = ""
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	f := driveFixture(t, nil)
	if _, err := a.WriteDriveResumable(ctx, "peer", "Docs", "x", "", f); !errors.Is(err, ErrDriveUnsupported) {
		t.Fatal(err)
	}
	g.ResumeDir = t.TempDir()
	os.Chmod(g.ResumeDir, 0700)
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	if sum, err := a.WriteDriveResumable(ctx, "peer", "Docs", "x", "", f); err != nil || sum != digest(nil) {
		t.Fatal(sum, err)
	}
}

func TestDriveResumeLarge(t *testing.T) {
	raw := os.Getenv("TAILSHARE_RESUME_MIB")
	if raw == "" {
		t.Skip("set TAILSHARE_RESUME_MIB=16..10240")
	}
	mib, err := strconv.Atoi(raw)
	if err != nil || mib < 16 || mib > 10240 {
		t.Fatal("invalid MiB")
	}
	size := int64(mib) << 20
	a, b, g := driveWriterPair(t, allowDriveWrite)
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	g.ResumeDir = t.TempDir()
	g.Quota = size
	g.TTL = time.Hour
	if err = os.Chmod(g.ResumeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	f := driveFixture(t, []byte("start"))
	if _, err = f.WriteAt([]byte("end"), size-3); err != nil {
		t.Fatal(err)
	}
	want, err := a.fileHash(ctx, io.NewSectionReader(f, 0, size))
	if err != nil {
		t.Fatal(err)
	}
	dial := a.cfg.Dial
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		c, err := dial(ctx, id)
		return &driveBreak{c, size / 2}, err
	}
	if _, err = a.WriteDriveResumable(ctx, "peer", "Docs", "x", "", f); err == nil {
		t.Fatal("no interruption")
	}
	for {
		b.mu.Lock()
		active := b.writeActive
		b.mu.Unlock()
		if !active {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	parts, err := ListPartials(g.ResumeDir)
	if err != nil || len(parts) != 1 || parts[0].Done < chunkSize || parts[0].Done > size/2 {
		t.Fatal(parts, err)
	}
	var wire atomic.Int64
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		c, err := dial(ctx, id)
		return countedWire{c, &wire}, err
	}
	start := time.Now()
	sum, err := a.WriteDriveResumable(ctx, "peer", "Docs", "x", "", f)
	elapsed := time.Since(start)
	b.Close()
	left := size - parts[0].Done
	if err != nil || sum != want || wire.Load() < left || wire.Load() > left+left/100+(1<<20) {
		t.Fatal(sum, err, wire.Load(), left)
	}
	dst, err := os.Open(filepath.Join(g.Dir, "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if hash, err := a.fileHash(ctx, dst); err != nil || hash != want {
		t.Fatal(hash, err)
	}
	if files, err := os.ReadDir(g.ResumeDir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	t.Logf("size=%d reused=%d wire=%d time=%v SHA-256=%s", size, parts[0].Done, wire.Load(), elapsed, sum)
}
