package main

import (
	"context"
	"io"
	"net/netip"
	"strings"
	"testing"

	"github.com/bropines/tailshare/lan"
)

func TestConsoleLANExplicitPin(t *testing.T) {
	a, err := lan.FromPrefix(netip.MustParsePrefix("192.168.10.2/24"))
	if err != nil {
		t.Fatal(err)
	}
	pins, err := openPins(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := console{lanAdapter: a, out: io.Discard, pins: pins, selfPin: strings.Repeat("12", 32)}
	fp := strings.Repeat("34", 32)
	for _, id := range []string{"lan:192.168.10.2", "lan:192.168.11.3", "lan:192.168.10.255", "nTablet", "127.0.0.1"} {
		if _, err := c.command(context.Background(), []string{"pin", id, fp}); err == nil {
			t.Fatal(id)
		}
	}
	const id = "lan:192.168.10.3"
	if _, err := c.command(context.Background(), []string{"pin", id, c.selfPin}); err == nil {
		t.Fatal("pinned own identity")
	}
	if _, err := c.command(context.Background(), []string{"pin", id, fp}); err != nil || pins.get(id) != fp {
		t.Fatal("manual pin", err)
	}
	if stop, err := c.command(context.Background(), []string{"unpin", id}); err != nil || !stop || pins.get(id) != "" {
		t.Fatal("revoke", err)
	}
}
