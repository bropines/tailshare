package core

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"
)

func TestAcceptWithBasis(t *testing.T) {
	a, b := pair(t, 0, -1)
	data := bytes.Repeat([]byte{27}, 2*int(chunkSize)+15)
	original := driveFixture(t, data)
	data[chunkSize]++
	src := driveFixture(t, data)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	sent := make(chan error, 1)
	go func() { sent <- a.SendOpenFile(ctx, "peer", src, "data", "") }()
	offer := b.next(t, "offer")
	if err := b.AcceptWithBasis(offer.ID, original); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	var ev Event
	for len(a.events) > 0 {
		ev = <-a.events
	}
	if ev.ReusedBytes != chunkSize+15 || ev.PayloadBytes != chunkSize {
		t.Fatal(ev)
	}
	for len(b.events) > 0 {
		ev = <-b.events
	}
	if ev.Type != "received" {
		t.Fatal(ev)
	}
	got, err := os.ReadFile(ev.Path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal(err)
	}
	if _, err = original.ReadAt(got[:1], chunkSize); err != nil || got[0] != 27 {
		t.Fatal(err)
	}
}

func TestBasisHardLink(t *testing.T) {
	f := driveFixture(t, []byte("original"))
	path := f.Name() + ".pieces"
	if sameBasis(f, path) {
		t.Fatal("missing part")
	}
	if err := os.Link(f.Name(), path); err != nil {
		t.Skip(err)
	}
	if !sameBasis(f, path) {
		t.Fatal("aliased file")
	}
}
