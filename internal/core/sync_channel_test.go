package core

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestSyncChannelIsolation(t *testing.T) {
	a, b, _ := driveWriterPair(t, allowDriveWrite)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pin := a.cfg.Pin("peer")
	if c, err := OpenSync(ctx, a.Engine, "peer", pin); err == nil {
		c.Close()
		t.Fatal("handler enabled implicitly")
	}
	if c, err := OpenSync(ctx, a.Engine, "peer", strings.Repeat("0", 64)); err == nil {
		c.Close()
		t.Fatal("wrong pin")
	}
	handler := func(ctx context.Context, peer, pin string, c net.Conn) error { <-ctx.Done(); return ctx.Err() }
	if err := SetSyncHandler(b.Engine, handler); err != nil {
		t.Fatal(err)
	}
	if err := SetSyncHandler(b.Engine, handler); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		c, err := OpenSync(ctx, a.Engine, "peer", pin)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	if c, err := OpenSync(ctx, a.Engine, "peer", pin); err == nil {
		c.Close()
		t.Fatal("unbounded sync connections")
	}
	if _, err := a.PeerCapabilities(ctx, "peer"); err != nil {
		t.Fatal(err)
	}
	b.Close()
}
