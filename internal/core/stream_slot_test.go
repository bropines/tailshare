package core

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func streamSlotPair(t *testing.T) (node, node) {
	t.Helper()
	return pairConfigured(t, 0, -1, [2]int{1, 1}, func(i int, c *Config) {
		if i == 1 {
			c.ConsumeStream = func(context.Context, Event, io.Reader) error { return ErrProtocol }
		}
	})
}

func TestPendingStreamAllowsSmallFile(t *testing.T) {
	a, b := streamSlotPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	stream := make(chan error, 1)
	src := strings.NewReader("a")
	go func() { stream <- a.SendStream(ctx, "peer", "a.bin", "application/octet-stream", 1, src) }()
	pending := b.next(t, "offer")
	if pending.Kind != "stream" {
		t.Fatal(pending.Kind)
	}
	path := filepath.Join(t.TempDir(), "tiny.txt")
	if err := os.WriteFile(path, []byte("tiny"), 0600); err != nil {
		t.Fatal(err)
	}
	file := make(chan error, 1)
	go func() { file <- a.SendFile(ctx, "peer", path, "", "") }()
	offer := b.next(t, "offer")
	if offer.Kind != "file" || b.Accept(offer.ID) != nil {
		t.Fatal("missing small file offer")
	}
	select {
	case err := <-file:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("small file blocked by pending stream")
	}
	got := fileResult(t, b)
	data, err := os.ReadFile(got.Path)
	if err != nil || got.Type != "received" || got.ID != offer.ID || string(data) != "tiny" {
		t.Fatal("small file not delivered intact", err)
	}
	if err := b.Reject(pending.ID); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(p7Wait(t, stream), ErrRejected) || src.Len() != 1 {
		t.Fatal("stream consumed without consent")
	}
}
