package core

import (
	"context"
	"fmt"
	"net/http"
	"syscall"
	"testing"
)

func TestCapabilitiesSDK(t *testing.T) {
	a, b := pairConfigured(t, 0, -1, [2]int{1, 5}, func(i int, c *Config) { c.Compression = true; c.AllowWiFi = i == 1 })
	c, err := a.PeerCapabilities(context.Background(), "peer")
	if err != nil || !c.Known || !c.PartialV2 || !c.Compression || !c.FastFiles || !c.WiFi || c.Streams || c.MaxStreams != 5 || c.MaxFileSize != 1<<40 {
		t.Fatal(c, err)
	}
	if s := b.Storage(); !s.Enabled || s.MaxInboxBytes != 8<<30 || s.ReservedBytes != 0 {
		t.Fatal(s)
	}
	if c, err := parseCapabilities(nil); err != nil || c.Known {
		t.Fatal(c, err)
	}
	h := http.Header{}
	h.Set("TailShare-Features", "v1,files")
	h.Set("TailShare-Max-Streams", "-1")
	h.Set("TailShare-Max-File", "100")
	if _, err := parseCapabilities(h); err != ErrProtocol {
		t.Fatal(err)
	}
	if ErrorCode(fmt.Errorf("private path: %w", syscall.ENOSPC)) != "no_space" {
		t.Fatal("classification")
	}
}
