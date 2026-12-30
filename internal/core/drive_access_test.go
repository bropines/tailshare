package core

import (
	"context"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// Opening a file on a slow volume can outlive the permission for its root.
func TestDriveRevokeDuringOpen(t *testing.T) {
	var denied, revokeOnOpen atomic.Bool
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	file := driveFixture(t, []byte("hello"))
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			c.Authorize = func(r AccessRequest) bool { return r.Kind != "drive-publish" || r.Name == "folder" && !denied.Load() }
		}
	})
	items := []Item{{Name: "folder", Dir: true}, {Name: "folder/test", Open: func() (*os.File, error) {
		if revokeOnOpen.Load() {
			denied.Store(true)
		}
		return os.Open(file.Name())
	}}}
	if err := b.PublishDrive(ctx, "peer", b.cfg.Pin("peer"), items, time.Minute); err != nil {
		t.Fatal(err)
	}
	list, err := a.ListDrive(ctx, "peer")
	if err != nil || len(list) != 2 {
		t.Fatal("listing", err)
	}
	r, err := a.OpenDrive(ctx, list[1].ID, "peer")
	if err != nil {
		t.Fatal(err)
	}
	revokeOnOpen.Store(true)
	p := make([]byte, 5)
	if n, err := r.ReadAt(p, 0); n != 0 || err == nil {
		t.Errorf("received %d bytes after revocation, err=%v", n, err)
	}
	if !denied.Load() {
		t.Fatal("no revocation")
	}
}

// A rejection after reading the response would still disclose the request.
func TestDriveRevokeDuringDial(t *testing.T) {
	var denied, requested atomic.Bool
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 0 {
			c.Authorize = func(AccessRequest) bool { return !denied.Load() }
			dial := c.Dial
			c.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				conn, err := dial(ctx, id)
				denied.Store(true)
				return conn, err
			}
		} else {
			c.Authorize = func(r AccessRequest) bool {
				if r.Kind == "drive" {
					requested.Store(true)
				}
				return true
			}
		}
	})
	if err := b.PublishDrive(ctx, "peer", b.cfg.Pin("peer"), []Item{{Name: "folder", Dir: true}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ListDrive(ctx, "peer"); err != ErrRejected || !denied.Load() || requested.Load() {
		t.Fatalf("err=%v, revoked=%t, request reached publisher=%t", err, denied.Load(), requested.Load())
	}
}
