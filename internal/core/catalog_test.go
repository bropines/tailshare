package core

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCatalogAccess(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	data := []byte("only shared bytes")
	src := driveFixture(t, data)
	list := []Item{{Name: "tree", Dir: true}, {Name: "tree/file", Path: src.Name()}}
	if _, err := a.ListDrive(ctx, "peer"); err == nil {
		t.Fatal("default open")
	}
	if err := b.PublishDrive(ctx, "peer", strings.Repeat("0", 64), list, time.Hour); err != ErrUntrusted {
		t.Fatal(err)
	}
	publish := func(ttl time.Duration) {
		if err := b.PublishDrive(ctx, "peer", b.cfg.Pin("peer"), list, ttl); err != nil {
			t.Fatal(err)
		}
	}
	publish(time.Minute)
	rows, err := a.ListDrive(ctx, "peer")
	if err != nil || len(rows) != 2 || rows[1].Name != "tree/file" {
		t.Fatal(rows, err)
	}
	r, err := a.OpenDrive(ctx, rows[1].ID, "peer")
	if err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if _, err = r.Fetch(ctx, &dst, nil); err != nil || !bytes.Equal(dst.Bytes(), data) {
		t.Fatal(err)
	}
	if err = os.WriteFile(src.Name(), []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Fetch(ctx, io.Discard, nil); err == nil {
		t.Fatal("stale")
	}
	b.StopDrive()
	if _, err = a.ListDrive(ctx, "peer"); err == nil {
		t.Fatal("not revoked")
	}
	publish(100 * time.Millisecond)
	time.Sleep(150 * time.Millisecond)
	if _, err = a.ListDrive(ctx, "peer"); err == nil {
		t.Fatal("not expired")
	}
}
