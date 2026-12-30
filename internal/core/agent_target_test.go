package core

import (
	"context"
	"strings"
	"testing"
)

// Check the second pin lookup at operation entry. A rotation after host
// consent must never redirect an existing tool to the replacement peer.
func TestAgentTarget(t *testing.T) {
	pin := strings.Repeat("a", 64)
	e := &Engine{cfg: Config{Pin: func(string) string { return pin }}}
	ctx := WithTarget(context.Background(), "peer", pin)
	if e.targetPin(ctx, "peer") != pin || e.targetPin(ctx, "other") != "" {
		t.Fatal("wrong target scope")
	}
	pin = strings.Repeat("b", 64)
	if value := e.bind(ctx, "peer").Value(expectedPin{}); value != "" {
		t.Fatal("rebound to new certificate", value)
	}
	if _, err := e.OpenDrive(ctx, pin, "peer"); err != ErrUntrusted {
		t.Fatal(err)
	}
	if _, err := e.ListDrive(ctx, "peer"); err != ErrUntrusted {
		t.Fatal(err)
	}
	if e.targetPin(context.Background(), "peer") != pin {
		t.Fatal("ordinary calls lost current pin")
	}
}
