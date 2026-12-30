package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

type driveRecoveryRun struct {
	Profile, Address, Pin, Snapshot, Dest string
	Capacity, DropAfter, Size             int64
}
type driveRecoveryConn struct {
	net.Conn
	count *atomic.Int64
	drop  int64
}

func (c driveRecoveryConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.count.Add(int64(n)) >= c.drop && c.drop > 0 {
		c.Conn.Close()
		return 0, net.ErrClosed
	}
	return n, err
}

// Two separate clients exercise the native Drive command against a real
// loopback server. Set TAILSHARE_DRIVE_LARGE=1 for the 512 MiB case.
func TestDriveRecovery(t *testing.T) {
	if raw := os.Getenv("TAILSHARE_DRIVE_RECOVERY_CHILD"); raw != "" {
		var run driveRecoveryRun
		if err := json.Unmarshal([]byte(raw), &run); err != nil || !strings.HasPrefix(run.Address, "127.0.0.1:") {
			t.Fatal("bad recovery fixture")
		}
		run.download(t)
		return
	}
	size, capMB, drop := int64(19<<20+123), int64(4), int64(13<<20)
	if os.Getenv("TAILSHARE_DRIVE_LARGE") == "1" {
		size, capMB, drop = 512<<20+123, 64, 180<<20
	}
	root := t.TempDir()
	filename := filepath.Join(root, "input")
	f, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(f, h), rand.New(rand.NewSource(888)), size); err != nil {
		t.Fatal(err)
	}
	peer, err := tailshare.LoadIdentity(filepath.Join(root, "publisher.pem"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := tailshare.LoadIdentity(filepath.Join(root, "receiver.pem"))
	if err != nil {
		t.Fatal(err)
	}
	clientPin := tailshare.Fingerprint(client)
	drive, err := tailshare.NewDrive(t.Context(), f, map[string]string{"peer": clientPin})
	if err != nil {
		t.Fatal(err)
	}
	cfg := tailshare.Config{Certificate: peer, Drive: drive, Pin: func(string) string { return clientPin }, Identify: func(context.Context, net.Conn) (string, error) { return "peer", nil }, Dial: func(context.Context, string) (net.Conn, error) { return nil, net.ErrClosed }, Event: func(tailshare.Event) {}}
	server, err := tailshare.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go server.Serve(ln)
	dest := filepath.Join(root, "result")
	run := driveRecoveryRun{Profile: root, Address: ln.Addr().String(), Pin: tailshare.Fingerprint(peer), Snapshot: drive.ID(), Dest: dest, Capacity: capMB << 20, DropAfter: drop, Size: size}
	for i := 0; i < 2; i++ {
		raw, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDriveRecovery$", "-test.v")
		cmd.Env = append(os.Environ(), "TAILSHARE_DRIVE_RECOVERY_CHILD="+string(raw))
		output, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("client %d: %v %s", i, err, output)
		}
		t.Logf("client %d: %s", i, output)
		temporary, err := filepath.Glob(filepath.Join(root, ".tailshare-drive-*"))
		if err != nil || len(temporary) != 0 {
			t.Fatal("staging file was not removed", err, temporary)
		}
		if i == 0 {
			if _, err := os.Lstat(dest); !os.IsNotExist(err) {
				t.Fatal("published incomplete file", err)
			}
			run.DropAfter = 0
		}
	}
	result, err := os.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	actual := sha256.New()
	n, err := io.Copy(actual, result)
	if err != nil || n != size || fmt.Sprintf("%x", actual.Sum(nil)) != fmt.Sprintf("%x", h.Sum(nil)) {
		t.Fatal("size or SHA-256 mismatch", n, err)
	}
	t.Logf("%d bytes, SHA-256 %x", n, actual.Sum(nil))
}

func (run driveRecoveryRun) download(t *testing.T) {
	wire := new(atomic.Int64)
	client, err := tailshare.LoadIdentity(filepath.Join(run.Profile, "receiver.pem"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := tailshare.Config{Certificate: client, Pin: func(string) string { return run.Pin }, Identify: func(context.Context, net.Conn) (string, error) { return "peer", nil }, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		if run.DropAfter > 0 && wire.Load() >= run.DropAfter {
			return nil, net.ErrClosed
		}
		c, err := new(net.Dialer).DialContext(ctx, "tcp4", run.Address)
		if err != nil {
			return nil, err
		}
		return driveRecoveryConn{c, wire, run.DropAfter}, nil
	}, Event: func(tailshare.Event) {}}
	e, err := tailshare.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s := &guiSession{engine: e, dir: run.Profile, prefs: settings{Disk: run.Capacity >> 20}}
	used := func() int64 {
		var n int64
		if err := filepath.WalkDir(run.Profile, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if filepath.Ext(path) == ".blk" {
				st, err := d.Info()
				if err != nil {
					return err
				}
				n += st.Size()
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if n > run.Capacity {
			t.Fatalf("quota %d exceeded: %d", run.Capacity, n)
		}
		return n
	}
	before := used()
	output := uiMsg{}
	err = s.readDrive(t.Context(), uiCommand{Cmd: "drive-get", ID: "peer", FP: run.Pin, Value: run.Snapshot, Paths: []string{run.Dest}}, output)
	t.Logf("cache before %d after %d wire %d reused %v", before, used(), wire.Load(), output["reused"])
	if run.DropAfter > 0 {
		if err == nil || wire.Load() < run.DropAfter || used() == 0 {
			t.Fatal("did not preserve extents across network error", err)
		}
		return
	}
	// No repeated data in the seeded fixture. Allow TLS and HTTP overhead.
	if err != nil || before == 0 || output["reused"] != before || wire.Load() > (run.Size-before)*102/100+65536 {
		t.Fatal("did not resume", err)
	}
}
