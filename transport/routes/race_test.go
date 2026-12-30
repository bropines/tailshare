package routes

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	ts "github.com/bropines/tailshare"
)

func stalled(ctx context.Context, _ string) (net.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRaceDelay(t *testing.T) {
	for _, delay := range []time.Duration{-1, pathTimeout} {
		if _, err := NewWithPolicy("p", false, Policy{RaceDelay: delay}, Path{Name: "a", Dial: dial}); err != ts.ErrProtocol {
			t.Fatal(err)
		}
	}
	for _, delay := range []time.Duration{0, 150 * time.Millisecond} {
		synctest.Test(t, func(t *testing.T) {
			s, err := NewWithPolicy("p", false, Policy{RaceDelay: delay}, Path{Name: "stalled", Dial: stalled}, Path{Name: "other", Dial: dial})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			c, err := s.Dial(t.Context(), "p")
			if err != nil || s.Name(c) != "other" {
				t.Fatal(err, s.Stats())
			}
			c.Close()
			want, failures := delay, 0
			if delay == 0 {
				want, failures = pathTimeout, 1
			}
			if time.Since(start) != want || s.Stats()[0].Failures != failures {
				t.Fatal(time.Since(start), s.Stats())
			}
			checkReleased(t, s)
		})
	}
}

func checkReleased(t *testing.T, s *Selector) {
	t.Helper()
	for _, st := range s.Stats() {
		if st.Active != 0 {
			t.Fatal(st)
		}
	}
}

func TestRaceVeto(t *testing.T) {
	for _, denied := range []error{nil, ts.ErrUntrusted, ts.ErrProtocol, ts.ErrRejected} {
		synctest.Test(t, func(t *testing.T) {
			a, b := net.Pipe()
			defer b.Close()
			x, y := net.Pipe()
			defer y.Close()
			s, err := NewWithPolicy("p", false, Policy{RaceDelay: time.Millisecond}, Path{Name: "slow", Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				<-ctx.Done()
				if denied != nil {
					return a, &net.OpError{Op: "dial", Err: errors.Join(denied, ctx.Err())}
				}
				return a, nil
			}}, Path{Name: "fast", Dial: func(context.Context, string) (net.Conn, error) { return x, nil }})
			if err != nil {
				t.Fatal(err)
			}
			c, err := s.Dial(t.Context(), "p")
			if denied == nil {
				if err != nil || s.Name(c) != "fast" {
					t.Fatal(err, s.Stats())
				}
				c.Close()
			} else if c != nil || !errors.Is(err, denied) {
				t.Fatalf("denial lost: %v %v", c, err)
			}
			for _, peer := range []net.Conn{b, y} {
				if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
					t.Fatal(err)
				}
			}
			checkReleased(t, s)
			for _, st := range s.Stats() {
				if st.Failures != 0 {
					t.Fatal(st)
				}
			}
		})
	}
}

func TestRaceCostAndBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := func(name string) Path { return Path{Name: name, Dial: dial} }
		s, err := NewWithPolicy("p", false, Policy{AllowMetered: true, RaceDelay: time.Millisecond, Networks: map[string]Network{
			"a": {Available: true}, "cell": {Available: true, Metered: true}, "cold": {Available: true}, "wifi": {Available: true},
		}}, Path{Name: "a", Dial: stalled}, path("cell"), path("cold"), path("wifi"))
		if err != nil {
			t.Fatal(err)
		}
		s.paths[2].stats.BackoffUntil = time.Now().Add(time.Second)
		c, err := s.Dial(t.Context(), "p")
		st := s.Stats()
		if err != nil || s.Name(c) != "wifi" || st[1].Dials != 0 || st[2].Dials != 0 {
			t.Fatal(err, st)
		}
		c.Close()
		checkReleased(t, s)
	})
}

func TestRaceCancelAndWithdrawal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := NewWithPolicy("p", false, Policy{RaceDelay: time.Millisecond}, Path{Name: "a", Dial: stalled}, Path{Name: "b", Dial: stalled}, Path{Name: "c", Dial: stalled})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := s.Dial(ctx, "p"); done <- err }()
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		if st := s.Stats(); st[0].Active != 1 || st[1].Active != 1 || st[2].Active != 0 {
			t.Fatal(st)
		}
		if err := s.SetNetwork("a", Network{}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if st := s.Stats(); st[0].Active != 0 || st[1].Active != 1 || st[2].Active != 1 {
			t.Fatal(st)
		}
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
		checkReleased(t, s)
		for _, st := range s.Stats() {
			if st.Failures != 0 {
				t.Fatal(st)
			}
		}
	})
}

func BenchmarkRaceDelay(b *testing.B) {
	for _, delay := range []time.Duration{0, 150 * time.Millisecond} {
		b.Run(delay.String(), func(b *testing.B) {
			for b.Loop() {
				s, _ := NewWithPolicy("p", false, Policy{RaceDelay: delay}, Path{Name: "stalled", Dial: stalled}, Path{Name: "fast", Dial: dial})
				c, err := s.Dial(b.Context(), "p")
				if err != nil {
					b.Fatal(err)
				}
				c.Close()
			}
		})
	}
}

func TestRaceImmediateFailure(t *testing.T) {
	for _, fail := range []error{io.EOF, ts.ErrUntrusted, context.Canceled} {
		synctest.Test(t, func(t *testing.T) {
			s, err := NewWithPolicy("p", false, Policy{RaceDelay: time.Second}, Path{Name: "a", Dial: func(context.Context, string) (net.Conn, error) { return nil, fail }}, Path{Name: "b", Dial: dial})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			c, err := s.Dial(t.Context(), "p")
			if time.Since(start) != 0 {
				t.Fatal("waited after a prompt error")
			}
			st := s.Stats()
			if fail == io.EOF {
				if err != nil || s.Name(c) != "b" || st[0].Failures != 1 {
					t.Fatal(err, st)
				}
				c.Close()
			} else if err != fail || c != nil || st[1].Dials != 0 || st[0].Failures != 0 {
				t.Fatal(err, st)
			}
			checkReleased(t, s)
		})
	}
}
