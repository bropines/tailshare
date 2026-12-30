package routes

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func TestMetered(t *testing.T) {
	ctx := context.Background()
	states := map[string]Network{"cell": {Available: true, Metered: true}, "wifi": {Available: true}}
	s, err := NewWithPolicy("p", false, Policy{Networks: states}, Path{Name: "cell", Dial: dial}, Path{Name: "wifi", Dial: dial})
	if err != nil {
		t.Fatal(err)
	}
	states["cell"] = Network{Available: true}
	c, err := s.Dial(ctx, "p")
	if err != nil || s.Name(c) != "wifi" || s.Stats()[0].Dials != 0 {
		t.Fatal(err, s.Stats())
	}
	defer c.Close()
	if err := s.SetNetwork("wifi", Network{Available: true, Metered: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dial(ctx, "p"); err != net.ErrClosed || s.Stats()[0].Dials != 0 || s.Stats()[1].Active != 0 {
		t.Fatal(err, s.Stats())
	}
	if err := s.SetAllowMetered(true); err != nil {
		t.Fatal(err)
	}
	cell, err := s.Dial(ctx, "p")
	if err != nil || s.Name(cell) != "cell" {
		t.Fatal(err, s.Stats())
	}
	defer cell.Close()
	if err := s.SetAllowMetered(false); err != nil {
		t.Fatal(err)
	}
	if _, err := cell.Write([]byte("blocked")); err != net.ErrClosed || s.Stats()[0].Active != 0 {
		t.Fatal(err, s.Stats())
	}
	if err := s.SetNetwork("wifi", Network{Available: true}); err != nil {
		t.Fatal(err)
	}
	wifi, err := s.Dial(ctx, "p")
	if err != nil || s.Name(wifi) != "wifi" {
		t.Fatal(err, s.Stats())
	}
	wifi.Close()
}

func TestPolicyValidation(t *testing.T) {
	path := Path{Name: "a", Dial: dial}
	for _, p := range []Policy{{Adaptive: true}, {Networks: map[string]Network{}}, {Networks: map[string]Network{"b": {Available: true}}}} {
		if _, err := NewWithPolicy("p", false, p, path); err != ts.ErrProtocol {
			t.Fatal(p, err)
		}
	}
	s, _ := New("p", true, path)
	if s.SetNetwork("a", Network{}) != ts.ErrProtocol || s.SetAllowMetered(true) != ts.ErrProtocol {
		t.Fatal("mutated legacy selector")
	}
	s, _ = NewWithPolicy("p", true, Policy{}, path)
	if s.SetNetwork("b", Network{}) != ts.ErrProtocol || s.SetNetwork("", Network{}) != ts.ErrProtocol {
		t.Fatal("unknown route accepted")
	}
}

func TestRevokePending(t *testing.T) {
	for _, denied := range []bool{false, true} {
		started := make(chan struct{})
		p := Path{Name: "a", Dial: func(ctx context.Context, _ string) (net.Conn, error) {
			close(started)
			<-ctx.Done()
			err := ctx.Err()
			if denied {
				err = errors.Join(err, ts.ErrUntrusted)
			}
			return nil, &net.OpError{Op: "dial", Err: err}
		}}
		s, _ := NewWithPolicy("p", false, Policy{}, p, Path{Name: "b", Dial: dial})
		done := make(chan error, 1)
		go func() {
			c, err := s.Dial(context.Background(), "p")
			if c != nil {
				c.Close()
			}
			done <- err
		}()
		<-started
		if err := s.SetNetwork("a", Network{}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if denied {
				if !errors.Is(err, ts.ErrUntrusted) || s.Stats()[1].Dials != 0 {
					t.Fatal(err, s.Stats())
				}
			} else if err != nil || s.Stats()[1].Dials != 1 {
				t.Fatal(err, s.Stats())
			}
		case <-time.After(time.Second):
			t.Fatal("dial still waiting after withdrawal")
		}
		if st := s.Stats()[0]; st.Active != 0 || st.Failures != 0 {
			t.Fatal(st)
		}
	}
}

func TestAdaptiveRebalance(t *testing.T) {
	s, err := NewWithPolicy("p", true, Policy{Adaptive: true}, Path{Name: "a", Dial: dial}, Path{Name: "b", Dial: dial})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := s.Dial(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { c.Close() }()
	s.OnBlockACK("wrong", c, 1<<20, time.Second)
	s.OnBlockACK("p", c, 1<<20, 0)
	if s.Stats()[0].ACKs != 0 {
		t.Fatal("invalid samples")
	}
	// Model an SDK slot reusing its socket until retirement. After
	// exchanging speeds, the selector must revisit the previously slow lane.
	for _, fast := range []string{"a", "b"} {
		var stable time.Duration
		for i := range 320 {
			elapsed := 1600 * time.Millisecond
			if s.Name(c) == fast {
				elapsed = 80 * time.Millisecond
			}
			if i >= 64 {
				stable += elapsed
			}
			s.OnBlockACK("p", c, 1_000_000, elapsed)
			if c.(*connection).RetireAfterACK() {
				c.Close()
				c, err = s.Dial(ctx, "p")
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		// Include the cost of probes in useful throughput on stable links.
		if goodputMbps := 256 * 8 / stable.Seconds(); goodputMbps < 90 {
			t.Fatal(fast, goodputMbps, s.Stats())
		}
	}
}
