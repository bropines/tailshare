package daemon

import (
	"context"
	ts "github.com/bropines/tailshare"
	"net"
	"testing"
)

func TestAgentIsOptIn(t *testing.T) {
	f := makeFixture(t)
	pin := ts.Fingerprint(identity(t))
	f.cfg.IPC.Clients[pin] = Agent
	if s, err := New(f.cfg); err == nil {
		s.Close()
		t.Fatal("granted without agent handler")
	}
	f.cfg.IPC.ServeAgent = func(context.Context, string, net.Conn) error { return nil }
	a, err := newAuthority(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.admit(&session{pin: pin}); err != nil {
		t.Fatal(err)
	}
	if _, err = a.admit(&session{pin: pin}); err != ts.ErrBusy {
		t.Fatal("parallel session", err)
	}
	for range 3 {
		other := ts.Fingerprint(identity(t))
		a.grants[other] = Agent
		if _, err = a.admit(&session{pin: other}); err != nil {
			t.Fatal(err)
		}
	}
	other := ts.Fingerprint(identity(t))
	a.grants[other] = Agent
	if _, err = a.admit(&session{pin: other}); err != ts.ErrBusy {
		t.Fatal("excess agent", err)
	}
	if displaced, err := a.admit(&session{pin: ts.Fingerprint(f.client)}); err != nil || displaced != nil {
		t.Fatal("controller lost capacity", err)
	}
}
