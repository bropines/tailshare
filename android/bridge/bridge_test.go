package bridge

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func TestStrictRoute(t *testing.T) {
	fp := strings.Repeat("a", 64)
	self := strings.Repeat("c", 64)
	remote := peer{"node", "100.64.0.2", fp}
	newVPN := func(peers ...peer) (*route, error) {
		raw, _ := encode(peers)
		return newRoute("100.64.0.1/32", "self", raw, self)
	}
	if _, err := newVPN(remote); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []peer{{"node", "10.0.0.1", fp}, {"node", "100.64.0.1", fp}, {"self", remote.IP, fp}, {"node", remote.IP, self}, {"lan:x", remote.IP, fp}, {"node", remote.IP, ""}} {
		if _, err := newVPN(bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if _, err := newVPN(remote, remote); err == nil {
		t.Fatal("duplicate id")
	}
	raw, _ := encode([]peer{{"lan:192.168.5.2", "192.168.5.2", fp}})
	if _, err := newRoute("192.168.4.1/24", "lan:192.168.4.1", raw, self); err == nil {
		t.Fatal("foreign subnet")
	}
}
func TestInvalidACL(t *testing.T) {
	if _, err := Open(t.TempDir(), "192.168.1.1/24", "lan:192.168.1.1", "[]", "{", 1<<20, 0, 0, false, false, false, false); err == nil || strings.Contains(err.Error(), "bind") {
		t.Fatal(err)
	}
}

// Run via ../test-lan.sh to bind both endpoints inside a network namespace.
func TestPrivateLAN(t *testing.T) {
	if os.Getenv("TAILSHARE_ANDROID_LAB") != "1" {
		t.Skip("requires isolated LAN")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dirA, dirB := t.TempDir(), t.TempDir()
	fp := func(dir string) string {
		c, err := ts.LoadIdentity(filepath.Join(dir, "identity.pem"))
		if err != nil {
			t.Fatal(err)
		}
		return ts.Fingerprint(c)
	}
	a, b := "192.168.204.1", "192.168.204.2"
	open := func(dir, ip, other, pin, acl string) *Session {
		pins, _ := encode([]peer{{"lan:" + other, other, pin}})
		s, err := Open(dir, ip+"/24", "lan:"+ip, pins, acl, 16<<20, 0, 2, true, false, false, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	left := open(dirA, a, b, fp(dirB), "")
	right := open(dirB, b, a, fp(dirA), "{\"version\":1,\"default\":\"deny\",\"devices\":{\"lan:"+a+"\":{\"receive\":[\"file\"],\"send\":[\"text\"],\"readDrive\":true}}}")
	if err := left.SendText("lan:"+b, "must fail", false); err == nil {
		t.Fatal("ACL ignored")
	}
	receive := func(s *Session, send func() error) ts.Event {
		done := make(chan error, 1)
		go func() { done <- send() }()
		var got ts.Event
		for done != nil || got.Type == "" {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
				done = nil
			case ev := <-s.events:
				raw, err := encode(ev)
				if err != nil {
					t.Fatal(err)
				}
				var copy ts.Event
				if json.Unmarshal([]byte(raw), &copy) != nil {
					t.Fatal("event encoding")
				}
				switch ev.Type {
				case "offer":
					if err := s.Decide(ev.ID, "accept"); err != nil {
						t.Fatal(err)
					}
				case "received":
					got = ev
				}
			}
		}
		return got
	}
	msg := receive(left, func() error { return right.SendText("lan:"+a, "Тест", false) })
	if msg.Text != "Тест" {
		t.Fatal("wrong message")
	}
	f, err := os.CreateTemp(t.TempDir(), "sample")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data := strings.Repeat("file.", 1000000)
	if _, err = f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	file := receive(right, func() error { return left.SendFile("lan:"+b, "sample.bin", "application/octet-stream", int64(f.Fd())) })
	got, err := os.ReadFile(file.Path)
	if err != nil || string(got) != data {
		t.Fatal("wrong content", err)
	}
	if _, err = f.Stat(); err != nil {
		t.Fatal("FD ownership lost", err)
	}
	if err = left.engine.PublishDrive(ctx, "lan:"+b, fp(dirB), []ts.Item{{Name: "sample.bin", Path: f.Name()}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	raw, err := right.ListDrive("lan:" + a)
	var files []ts.DriveEntry
	if err != nil || json.Unmarshal([]byte(raw), &files) != nil || len(files) != 1 || files[0].Name != "sample.bin" {
		t.Fatal(raw, err)
	}
	// With 16 MiB available and 5 MB already received, exactly two more fit.
	for range 2 {
		path, err := right.Download("lan:"+a, files[0].ID)
		if err != nil || filepath.Dir(path) != filepath.Join(dirB, "inbox") {
			t.Fatal(path, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != data {
			t.Fatal("wrong Drive content", err)
		}
	}
	if path, err := right.Download("lan:"+a, files[0].ID); err != ts.ErrBusy || path != "" {
		t.Fatal("shared quota bypassed", path, err)
	}
	if _, err = left.route.identify(ctx, stub{addr: &net.TCPAddr{IP: net.ParseIP("192.168.204.3"), Port: 3333}}); err == nil {
		t.Fatal("wrong IP authorized")
	}
}

type stub struct {
	net.Conn
	addr net.Addr
}

func (s stub) RemoteAddr() net.Addr { return s.addr }

func TestVPNAuthenticatedSource(t *testing.T) {
	pins, _ := encode([]peer{{"nRemote", "100.65.0.9", strings.Repeat("a", 64)}})
	r, err := newRoute("100.64.0.1/32", "nSelf", pins, strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"100.65.0.9", "100.65.0.8", "127.0.0.1", "192.168.1.1"} {
		id, err := r.identify(t.Context(), stub{addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 3210}})
		if ip == "100.65.0.9" {
			if err != nil || id != "nRemote" {
				t.Fatal(id, err)
			}
		} else if err == nil || id != "" {
			t.Fatal("unpaired source", ip)
		}
	}
}
