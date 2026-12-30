package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/bropines/tailshare"
)

func TestCloudProjection(t *testing.T) {
	id := strings.Repeat("ab", 32)
	file := tailshare.DriveEntry{Name: "Audio/Live/🎵.flac", Size: 123, ID: id}
	rows := []tailshare.DriveEntry{file, {Name: "Audio", Dir: true}, {Name: "Empty", Dir: true}, {Name: "copy", Size: 123, ID: id}}
	plan, err := planProjection(rows)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.dirs, []string{"Audio", "Audio/Live", "Empty"}) || len(plan.files) != 2 || len(plan.sizes) != 1 {
		t.Fatal(plan)
	}

	for _, name := range []string{"", "..", "/a", "b/../c", "./d", "a//b", "C:/win", "a:b", "bad\\share", "CON.txt", "LPT²", "a. ", "\x00", "audio/other", "Audio/Live", "Audio/Live/🎵.flac/child", file.Name, strings.Repeat("d/", 32) + "f"} {
		bad := file
		bad.Name = name
		if _, err := planProjection([]tailshare.DriveEntry{file, bad}); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for _, bad := range []tailshare.DriveEntry{{Name: "x", ID: id, Size: 124}, {Name: "x", ID: id, Dir: true}, {Name: "x", ID: "aa"}, {Name: "x", ID: strings.Repeat("z", 64)}, {Name: "x", ID: id, Size: -1}} {
		if _, err := planProjection([]tailshare.DriveEntry{file, bad}); err == nil {
			t.Fatal(bad)
		}
	}
}

type cloudTestReader struct {
	*testSource
	closed bool
}

func (r *cloudTestReader) Close() error { r.closed = true; return nil }

func TestCloudCatalogHydration(t *testing.T) {
	id := [32]byte{5}
	key := hex.EncodeToString(id[:])
	body := bytes.Repeat([]byte("abcd"), 2500)
	n := int64(len(body))
	plan, err := planProjection([]tailshare.DriveEntry{{Name: "a", ID: key, Size: n}})
	if err != nil {
		t.Fatal(err)
	}
	var r *cloudTestReader
	h := catalogHydration{plan: plan, gate: make(chan struct{}, 1), open: func(ctx context.Context, got string) (projectionReader, error) {
		if got != key {
			t.Fatal(got)
		}
		r = &cloudTestReader{testSource: &testSource{Reader: bytes.NewReader(body)}}
		return r, nil
	}}
	write := func(off int64, b []byte) error {
		if off != 4096 || !bytes.Equal(b, body[4096:]) {
			t.Fatal(off, len(b))
		}
		return nil
	}
	ctx := t.Context()
	if h.read(ctx, [32]byte{}, n, 0, 4096, write) == nil || h.read(ctx, id, n+1, 0, 4096, write) == nil || h.read(ctx, id, n, 1, 4096, write) == nil || r != nil {
		t.Fatal("opened before validation")
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(h.read(stopped, id, n, 0, 4096, write), context.Canceled) || r != nil {
		t.Fatal("opened after cancellation")
	}
	if err = h.read(ctx, id, n, 4096, n-4096, write); err != nil || !r.closed {
		t.Fatal(err)
	}
	if err = h.read(ctx, id, n, 0, 4096, func(int64, []byte) error { return io.ErrClosedPipe }); !errors.Is(err, io.ErrClosedPipe) || !r.closed {
		t.Fatal(err)
	}
	body = body[:4096]
	if err = h.read(ctx, id, n, 0, 4096, write); !errors.Is(err, tailshare.ErrFile) || !r.closed {
		t.Fatal(err)
	}
}
