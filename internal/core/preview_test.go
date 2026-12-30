package core

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"os"
	"testing"
)

func TestPreviewAndRepair(t *testing.T) {
	ctx := context.Background()
	b := make([]byte, 12<<20)
	rand.New(rand.NewSource(77)).Read(b)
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
	c, err := r.SmartReader(ctx, CacheConfig{RAMBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p, q := c.Preview(ctx), c.Preview(ctx)
	defer q.Close()
	var _ io.ReadSeekCloser = p
	if _, err = p.Seek(-10, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	buf, err := io.ReadAll(p)
	if err != nil || !bytes.Equal(buf, b[len(b)-10:]) {
		t.Fatal(buf, err)
	}
	p.Close()
	if _, err = p.Read(buf); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err = io.ReadFull(q, buf); err != nil || !bytes.Equal(buf, b[:10]) {
		t.Fatal(err)
	}
	basis := driveFixture(t, b)
	if _, err = basis.WriteAt([]byte{b[0] ^ 255}, 0); err != nil {
		t.Fatal(err)
	}
	path, reused, err := r.RepairToInbox(ctx, basis)
	if err != nil || reused <= 0 || reused >= r.Size() {
		t.Fatal(reused, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, b) {
		t.Fatal(err)
	}
	if _, err = basis.ReadAt(buf, 0); err != nil || buf[0] != b[0]^255 {
		t.Fatal(err)
	}
	t.Log("reused", reused)
}
