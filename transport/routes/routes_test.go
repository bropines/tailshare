package routes

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"

	ts "github.com/bropines/tailshare"
)

func dial(context.Context, string) (net.Conn, error) { a, b := net.Pipe(); b.Close(); return a, nil }
func TestBalance(t *testing.T) {
	s, err := New("p", true, Path{Name: "a", Dial: dial}, Path{Name: "b", Dial: dial})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := s.Dial(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Dial(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name(a) == s.Name(b) || s.ValidateReuse(ctx, "p", b) != net.ErrClosed {
		t.Fatal(s.Stats())
	}
	a.Close()
	a.Close()
	b.Close()
	for _, p := range s.Stats() {
		if p.Active != 0 {
			t.Fatal(p)
		}
	}
}
func TestFallback(t *testing.T) {
	for _, fail := range []error{ts.ErrUntrusted, ts.ErrRejected, context.DeadlineExceeded} {
		s, _ := New("p", false, Path{Name: "a", Dial: func(context.Context, string) (net.Conn, error) { return nil, fail }}, Path{Name: "b", Dial: dial})
		for i := 0; i < 2; i++ {
			c, err := s.Dial(context.Background(), "p")
			if fail == context.DeadlineExceeded {
				if err != nil || s.Name(c) != "b" || s.Stats()[0].Dials != 1 {
					t.Fatal(s.Stats(), err)
				}
				c.Close()
			} else if err != fail || s.Stats()[1].Dials != 0 {
				t.Fatal(err)
			}
		}
	}
}

func TestPostDialFailureAndRecovery(t *testing.T) {
	ctx := context.Background()
	var broken bool
	server := make(chan net.Conn, 1)
	s, err := New("p", false, Path{Name: "one", Dial: func(context.Context, string) (net.Conn, error) {
		a, b := net.Pipe()
		if broken {
			b.Close()
		} else {
			server <- b
		}
		return a, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	broken = true
	for i := 1; i <= 2; i++ {
		// Two sockets from the same wave must not double the penalty.
		a, err := s.Dial(ctx, "p")
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.Dial(ctx, "p")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []net.Conn{a, b} {
			if _, err := c.Read(make([]byte, 1)); err != io.EOF {
				t.Fatal(err)
			}
			c.Close()
			c.Close()
		}
		if st := s.Stats()[0]; st.Failures != i || st.Active != 0 || st.BackoffUntil.IsZero() {
			t.Fatal(st)
		}
	}
	broken = false
	c, err := s.Dial(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	other := <-server
	defer other.Close()
	if s.Stats()[0].Failures != 2 {
		t.Fatal("premature recovery")
	}
	go other.Write([]byte{1})
	if _, err := c.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if st := s.Stats()[0]; st.Failures != 0 || !st.BackoffUntil.IsZero() {
		t.Fatal(st)
	}
}

func TestNoFallbackOnWrappedPolicyError(t *testing.T) {
	for _, denied := range []error{os.ErrPermission, ts.ErrProtocol, ts.ErrUntrusted, ts.ErrRejected, ts.ErrBusy, context.Canceled} {
		s, err := New("p", false, Path{Name: "primary", Dial: func(context.Context, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Err: denied}
		}}, Path{Name: "fallback", Dial: dial})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Dial(context.Background(), "p"); !errors.Is(err, denied) || s.Stats()[1].Dials != 0 || s.Stats()[0].Failures != 0 {
			t.Fatal(err, s.Stats())
		}
	}
}

func TestResponsiveEOF(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	s, err := New("peer", false, Path{Name: "lan", Dial: func(context.Context, string) (net.Conn, error) { return a, nil }})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Dial(context.Background(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	go func() { b.Write([]byte("ok")); b.Close() }()
	data, err := io.ReadAll(c)
	c.Close()
	if st := s.Stats()[0]; err != nil || string(data) != "ok" || st.Failures != 0 || !st.BackoffUntil.IsZero() {
		t.Fatal(st, err)
	}
}
