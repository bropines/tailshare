//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"context"
	"crypto/sha256"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/transport/routes"
)

// Run all opt-ins together. Both logical links terminate on the same real
// loopback receiver. The host allows cellular only after a Wi-Fi block ACK.
func TestOptionalControls(t *testing.T) {
	var budget ts.ResourceBudget
	f := makeReceiverFixture(t, &budget)
	cfg := &f.cfg
	cfg.ExclusiveProfile = true
	cfg.IPC.SessionInfo = true
	cfg.IPC.IdempotentEnqueue = true
	cfg.Engine.ReceiverFeedback = true
	cfg.Engine.MaxStreams = 2
	cfg.Quota = 32 << 20
	validate := func(ctx context.Context, _ string, _ net.Conn) error { return ctx.Err() }
	sel, err := routes.NewWithPolicy("other", true, routes.Policy{Adaptive: true, Networks: map[string]routes.Network{
		"wifi": {Available: true}, "cell": {Available: true, Metered: true},
	}}, routes.Path{Name: "wifi", Dial: cfg.Engine.Dial, Validate: validate}, routes.Path{Name: "cell", Dial: cfg.Engine.Dial, Validate: validate})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Engine.Dial = sel.Dial
	cfg.Engine.ValidateReuse = sel.ValidateReuse
	var switched atomic.Bool
	cfg.Engine.OnBlockACK = func(peer string, c net.Conn, n int64, d time.Duration) {
		sel.OnBlockACK(peer, c, n, d)
		if sel.Name(c) == "wifi" && switched.CompareAndSwap(false, true) {
			if sel.Stats()[1].Dials != 0 {
				t.Error("early metered use")
			}
			if err := budget.SetThermal(ts.ThermalCritical); err != nil {
				t.Error(err)
			}
			if err := sel.SetAllowMetered(true); err != nil {
				t.Error(err)
			}
			if err := sel.SetNetwork("wifi", routes.Network{}); err != nil {
				t.Error(err)
			}
		}
	}
	src := filepath.Join(t.TempDir(), "source")
	data := make([]byte, 20<<20+123)
	for i := range data {
		data[i] = byte(i * 7)
	}
	want := sha256.Sum256(data)
	if err = os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	var opens atomic.Int32
	cfg.Open = func(ctx context.Context, peer, token string) (*os.File, string, error) {
		if ClientFingerprint(ctx) != ts.Fingerprint(f.client) || peer != "other" || token != "picker" || opens.Add(1) != 1 {
			return nil, "", ts.ErrRejected
		}
		file, err := os.Open(src)
		return file, "proof.bin", err
	}
	s := f.service(t)
	c, closed, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if call(t, c, 1, `"method":"session.info"`).Code != "ok" {
		t.Fatal("session info")
	}
	first := call(t, c, 2, enqueueOnce)
	if first.Code != "ok" || first.Result.Handle == "" {
		t.Fatal(first)
	}
	c.Close()
	<-closed
	s.Close()
	<-s.ProfileReleased()
	s = f.service(t)
	c, closed, err = attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if got := call(t, c, 1, enqueueOnce); got != first || opens.Load() != 1 {
		t.Fatal(got, opens.Load())
	}
	c.Close()
	<-closed
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- s.Run(ctx) }()
	accepted, received := false, false
	for !received {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case ev := <-f.events:
			switch ev.Type {
			case "offer":
				if accepted || f.recv.Accept(ev.ID) != nil {
					t.Fatal("duplicate or invalid offer")
				}
				accepted = true
			case "received":
				file, err := os.Open(ev.Path)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				h := sha256.New()
				if _, err = io.Copy(h, file); err != nil || [32]byte(h.Sum(nil)) != want {
					t.Fatal("digest", err)
				}
				received = true
			case "progress":
			default:
				t.Fatal(ev.Type)
			}
		}
	}
	for {
		if j, _ := s.jobs.Get(first.Result.Handle); j.State == "delivered" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err(), sel.Stats())
		case <-time.After(5 * time.Millisecond):
		}
	}
	s.Close()
	if err = <-stopped; err != nil {
		t.Fatal(err)
	}
	if st := sel.Stats(); !accepted || !switched.Load() || st[0].Eligible || st[1].ACKs == 0 || st[1].Active != 0 {
		t.Fatal(st)
	}
}
