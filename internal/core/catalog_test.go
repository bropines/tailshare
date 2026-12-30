package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync/atomic"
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

func TestCatalogTimes(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx := t.Context()
	src := driveFixture(t, []byte("identical"))
	dup := driveFixture(t, []byte("identical"))
	times := []time.Time{time.Unix(1600000000, 123000000), time.Unix(1700000000, 234000000)}
	for i, f := range []*os.File{src, dup} {
		if err := os.Chtimes(f.Name(), times[i], times[i]); err != nil {
			t.Fatal(err)
		}
		st, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		times[i] = st.ModTime()
	}
	items := []Item{{Name: "dir", Dir: true}, {Name: "dir/b", Path: dup.Name()}, {Name: "dir/a", Open: func() (*os.File, error) { return os.Open(src.Name()) }}}
	if err := b.PublishDrive(ctx, "peer", b.cfg.Pin("peer"), items, time.Minute); err != nil {
		t.Fatal(err)
	}
	plain, err := a.ListDriveWithTimes(ctx, "peer")
	if err != nil || len(plain) != 3 {
		t.Fatal(err)
	}
	for _, item := range plain {
		if item.ModifiedMS != nil {
			t.Fatal("unexpected disclosure")
		}
	}
	if err = b.PublishDriveWithTimes(ctx, "peer", b.cfg.Pin("peer"), items, time.Minute); err != nil {
		t.Fatal(err)
	}
	timed, err := a.ListDriveWithTimes(ctx, "peer")
	if err != nil || len(timed) != 3 || timed[0].ModifiedMS != nil {
		t.Fatal(timed, err)
	}
	for i, stamp := range times {
		r := timed[i+1]
		if r.ModifiedMS == nil || *r.ModifiedMS != stamp.UnixMilli() || r.DriveEntry != plain[i+1].DriveEntry {
			t.Fatal(r, stamp)
		}
	}
	legacy, err := a.ListDrive(ctx, "peer")
	if err != nil || len(legacy) != len(timed) {
		t.Fatal(err)
	}
	b.pub.Lock()
	raw := b.pub.active.index
	b.pub.Unlock()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err = d.Decode(&legacy); err != nil {
		t.Fatal(err)
	}
	if legacy[1] != timed[1].DriveEntry || legacy[2] != timed[2].DriveEntry {
		t.Fatal(legacy)
	}
	a.cfg.Authorize = func(r AccessRequest) bool { return r.Name != "catalog" }
	if _, err = a.ListDriveWithTimes(ctx, "peer"); err != ErrRejected {
		t.Fatal(err)
	}
	a.cfg.Authorize = nil
	b.pub.Lock()
	b.pub.active.timed = []byte(`[{"name":"dir","dir":true,"modifiedMS":1}]`)
	b.pub.Unlock()
	if _, err = a.ListDriveWithTimes(ctx, "peer"); err != ErrProtocol {
		t.Fatal(err)
	}
}

// Simulate the legacy server, which silently closes unknown Drive keys.
// The fallback must stay on the original peer and its authenticated pin.
func TestCatalogTimesLegacy(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx := t.Context()
	src := driveFixture(t, []byte("legacy"))
	if err := b.PublishDrive(ctx, "peer", b.cfg.Pin("peer"), []Item{{Name: "a", Path: src.Name()}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	// Refuse the initial GET and allow only the legacy retry.
	var catalogChecks atomic.Int64
	b.cfg.Authorize = func(r AccessRequest) bool { return r.Name != "catalog" || catalogChecks.Add(1) > 1 }
	rows, err := a.ListDriveWithTimes(ctx, "peer")
	if err != nil || len(rows) != 1 || rows[0].Name != "a" || rows[0].ModifiedMS != nil {
		t.Fatal(rows, err)
	}
}
