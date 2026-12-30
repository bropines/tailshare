package routes

import (
	"context"
	"errors"
	ts "github.com/bropines/tailshare"
	"io"
	"net"
	"testing"
	"time"
)

func TestPlanETA(t *testing.T) {
	groups := map[string]string{"wifi": "lan", "tunnel": "lan"}
	s, err := NewWithPolicy("p", true, Policy{Adaptive: true, Planner: &Planner{Groups: groups}}, Path{Name: "wifi", Dial: dial}, Path{Name: "tunnel", Dial: dial}, Path{Name: "usb", Dial: dial})
	if err != nil {
		t.Fatal(err)
	}
	groups["wifi"] = "changed"
	for i, n := range []float64{10, 5, 2} {
		s.paths[i].stats.BytesPerSecond = n * 1024 * 1024
	}
	if err = s.SetRemaining(6 << 20); err != nil {
		t.Fatal(err)
	}
	if f := s.Forecast(); !f.Known || f.Remaining != 500*time.Millisecond {
		t.Fatal(f)
	}
	s.paths[1].stats.BytesPerSecond = 0
	c, err := s.Dial(t.Context(), "p")
	if err != nil || s.Name(c) != "wifi" {
		t.Fatal(c, err)
	}
	c.Close()
	if err = s.SetNetwork("wifi", Network{}); err != nil {
		t.Fatal(err)
	}
	if f := s.Forecast(); f.Remaining != 3*time.Second {
		t.Fatal(f)
	}
}

func TestPlannerLimits(t *testing.T) {
	for _, p := range []Planner{{MeteredBytes: -1}, {WriteStall: 1}, {Groups: map[string]string{"other": "bad"}}} {
		if _, err := NewWithPolicy("p", true, Policy{Planner: &p, Adaptive: true}, Path{Name: "wifi", Dial: dial}); err != ts.ErrProtocol {
			t.Fatal(err)
		}
	}
	a, b := net.Pipe()
	defer b.Close()
	s, err := NewWithPolicy("p", true, Policy{Adaptive: true, AllowMetered: true, Networks: map[string]Network{"cell": {Available: true, Metered: true}}, Planner: &Planner{MeteredBytes: 8}}, Path{Name: "cell", Dial: func(context.Context, string) (net.Conn, error) { return a, nil }})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Dial(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go io.Copy(io.Discard, b)
	if _, err = c.Write(make([]byte, 9)); !errors.Is(err, ts.ErrRejected) {
		t.Fatal(err)
	}
	if _, err = c.Write(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	if s.Forecast().MeteredBytes != 8 {
		t.Fatal(s.Forecast())
	}
	if _, err = s.Dial(t.Context(), "p"); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
}
func TestPlannerStalledWrite(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	s, err := NewWithPolicy("p", true, Policy{Adaptive: true, Planner: &Planner{WriteStall: time.Second}}, Path{Name: "wifi", Dial: func(context.Context, string) (net.Conn, error) { return a, nil }})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Dial(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	done := make(chan error, 1)
	go func() { _, err := c.Write([]byte("stall")); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("write unexpectedly succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no timeout")
	}
	c.Close()
	if stats := s.Stats()[0]; stats.Active != 0 || stats.Failures != 1 {
		t.Fatal(stats)
	}
}

func TestPlannerReopenAfterQuota(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	s, err := NewWithPolicy("p", true, Policy{Adaptive: true, AllowMetered: true, Networks: map[string]Network{"cell": {Available: true, Metered: true}, "wifi": {}}, Planner: &Planner{MeteredBytes: 8, WriteStall: time.Minute}},
		Path{Name: "cell", Dial: func(context.Context, string) (net.Conn, error) { return a, nil }, Validate: func(context.Context, string, net.Conn) error { return nil }}, Path{Name: "wifi", Dial: dial})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Dial(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go io.Copy(io.Discard, b)
	if _, err = c.Write(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	if err = s.SetNetwork("wifi", Network{Available: true}); err != nil {
		t.Fatal(err)
	}
	if err = s.ValidateReuse(t.Context(), "p", c); err != net.ErrClosed {
		t.Fatal(err)
	}
	c.Close()
	if c.(*connection).watch.timer != nil {
		t.Fatal("retained watchdog")
	}
	replacement, err := s.Dial(t.Context(), "p")
	if err != nil || s.Name(replacement) != "wifi" {
		t.Fatal(err)
	}
	replacement.Close()
}

func TestPlannerHistoryScope(t *testing.T) {
	policy := Policy{Adaptive: true, Planner: &Planner{}}
	p := Path{Name: "wifi", Dial: dial}
	s, _ := NewWithPolicy("p", true, policy, p)
	c, err := s.Dial(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	s.OnBlockACK("p", c, 1<<20, time.Second)
	c.Close()
	h := s.Remember("profile-1/wifi-5")
	fresh, _ := NewWithPolicy("p", true, policy, p)
	if fresh.Restore("profile-2/wifi-5", h) != 0 || fresh.Restore("profile-1/wifi-5", h) != 1 {
		t.Fatal("scope")
	}
	if v := fresh.Stats()[0]; v.BytesPerSecond != 1<<20 || v.ACKs != 0 || v.Dials != 0 {
		t.Fatal(v)
	}
	h.at = h.at.Add(-3 * time.Minute)
	if fresh.Restore("profile-1/wifi-5", h) != 0 {
		t.Fatal("stale")
	}
}
