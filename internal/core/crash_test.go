package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Simulate process loss after a real durable candidate map has been written
// and while a second block is being uploaded. The child exits without running
// defers. The parent starts two new engines with the original identities.
func TestPartialProcessCrash(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the four-second checkpoint")
	}
	if runtime.GOOS == "android" || runtime.GOOS == "ios" || runtime.GOOS == "js" || runtime.GOOS == "wasip1" {
		t.Skip("requires os/exec")
	}
	const childVar = "TAILSHARE_PARTIAL_CHILD"
	const abrupt = 82
	child := os.Getenv(childVar) == "1"
	var dir string
	if child {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
	} else {
		dir = t.TempDir()
		input := bytes.Repeat([]byte{7, 55, 128, 92}, int(chunkSize*2/4))
		if err := os.WriteFile(filepath.Join(dir, "input"), input, 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPartialProcessCrash$", "-test.timeout=25s")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), childVar+"=1", "TMPDIR="+dir, "TMP="+dir, "TEMP="+dir)
		log, err := cmd.CombinedOutput()
		var died *exec.ExitError
		if !errors.As(err, &died) || died.ExitCode() != abrupt {
			t.Fatalf("expected abrupt exit, got %v, %s", err, log)
		}
	}

	src := filepath.Join(dir, "input")
	data, err := os.ReadFile(src)
	if err != nil || len(data) != int(2*chunkSize) {
		t.Fatal(err)
	}
	inbox := filepath.Join(dir, "inbox")
	var cert [2]tls.Certificate
	for i, name := range []string{"sender.pem", "receiver.pem"} {
		cert[i], err = LoadIdentity(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	var sent, reused atomic.Int64
	a, b := pairConfigured(t, 0, -1, [2]int{1, 1}, func(i int, c *Config) {
		c.Certificate = cert[i]
		c.Pin = func(string) string { return Fingerprint(cert[1-i]) }
		if i == 1 {
			c.ReceiveDir = inbox
			return
		}
		c.DisableFastFiles = true
		dial := c.Dial
		c.Dial = func(ctx context.Context, id string) (net.Conn, error) {
			conn, err := dial(ctx, id)
			if err != nil {
				return nil, err
			}
			if child {
				return stalledUpload{conn, &sent, ctx.Done()}, nil
			}
			return countedWire{conn, &sent}, nil
		}
		c.Event = func(ev Event) {
			if ev.Type == "progress" {
				reused.Store(ev.ReusedBytes)
			}
		}
	})
	if !child {
		partials, err := ListPartials(inbox)
		if err != nil || len(partials) != 1 || partials[0].Done != chunkSize {
			t.Fatalf("recovered %+v, %v", partials, err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- a.SendFile(ctx, "peer", src, "data.bin", "application/octet-stream") }()
	ev := b.next(t, "offer")
	if err = b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	if child {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-done:
				t.Fatal("transfer finished before interruption", err)
			case <-ticker.C:
				files, err := os.ReadDir(inbox)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range files {
					if !strings.HasSuffix(f.Name(), ".pieces") {
						continue
					}
					st, err := f.Info()
					if err != nil {
						t.Fatal(err)
					}
					if st.Size() <= chunkSize || st.Size() >= 2*chunkSize {
						continue
					}
					p, err := readMap(filepath.Join(inbox, f.Name()))
					if err == nil && p.Done == chunkSize && p.has(0) && !p.has(1) {
						os.Exit(abrupt)
					}
				}
			}
		}
	}
	got := fileResult(t, b)
	if err := <-done; err != nil || got.Type != "received" {
		t.Fatal(err, got)
	}
	output, err := os.ReadFile(got.Path)
	if err != nil || !bytes.Equal(data, output) || reused.Load() != chunkSize || sent.Load() > chunkSize+(1<<20) {
		t.Fatal("recovery", err, len(output), reused.Load(), sent.Load())
	}
	if partials, err := ListPartials(inbox); err != nil || len(partials) != 0 {
		t.Fatal(partials, err)
	}
}

type stalledUpload struct {
	net.Conn
	sent *atomic.Int64
	done <-chan struct{}
}

func (c stalledUpload) Write(p []byte) (int, error) {
	if c.sent.Load() >= chunkSize+(512<<10) {
		<-c.done
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Write(p)
	c.sent.Add(int64(n))
	return n, err
}

// /dev/full is a kernel sink that returns ENOSPC for every write, with zero
// filesystem consumption. Exercise the real export path and retry locally.
func TestDriveExportENOSPC(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires the Linux /dev/full device")
	}
	st, err := os.Stat("/dev/full")
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		t.Skip("no /dev/full")
	}
	sink, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer sink.Close()
	data := bytes.Repeat([]byte("export"), 1<<16)
	r := cacheDrive(t, data, nil)
	c := cacheReader(t, r, CacheConfig{RAMBytes: 1 << 20})
	ctx := context.Background()
	if _, err = c.Fetch(ctx, sink, nil); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("expected disk exhaustion", err)
	}
	var dst bytes.Buffer
	n, err := c.Fetch(ctx, &dst, nil)
	if err != nil || n != int64(len(data)) || !bytes.Equal(data, dst.Bytes()) {
		t.Fatal("retry after ENOSPC", err, n)
	}
}
