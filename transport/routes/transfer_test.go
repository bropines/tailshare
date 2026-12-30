package routes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

// The gates force both paths to carry body bytes before either can finish.
type traffic struct {
	listeners [2]net.Listener
	done      <-chan struct{}
	seen      [2]chan struct{}
	crossed   [2]sync.Once
	bytes     [2]atomic.Int64
	cut       chan struct{}
	fault     sync.Once
	revoke    bool
}

type observedListener struct {
	net.Listener
	m     *traffic
	index int
}

func (l *observedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &observedTCP{TCPConn: c.(*net.TCPConn), m: l.m, index: l.index}, nil
}

func setupPaths(t *testing.T, ctx context.Context, revoke bool) (*traffic, net.Listener) {
	t.Helper()
	m := &traffic{done: ctx.Done(), cut: make(chan struct{}), revoke: revoke}
	for i := range m.listeners {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		m.listeners[i] = &observedListener{Listener: l, m: m, index: i}
		m.seen[i] = make(chan struct{})
	}
	merged, err := Merge(m.listeners[:]...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { merged.Close() })
	return m, merged
}

type observedTCP struct {
	*net.TCPConn
	m     *traffic
	index int
}

func (c *observedTCP) Read(p []byte) (int, error) {
	n, err := c.TCPConn.Read(p)
	m, i := c.m, c.index
	total := m.bytes[i].Add(int64(n))
	if total >= 256<<10 {
		m.crossed[i].Do(func() {
			close(m.seen[i])
			select {
			case <-m.seen[1-i]:
			case <-m.done:
			}
		})
	}
	// Break the second 4 MiB PUT on path zero, after one full block.
	// Keep path one alive, including its already pooled connection.
	if !m.revoke && total >= (4<<20)+(512<<10) {
		if i == 0 {
			m.fault.Do(func() {
				m.listeners[0].Close()
				c.SetLinger(0)
				c.Close()
				close(m.cut)
			})
		} else {
			select {
			case <-m.cut:
			case <-m.done:
			}
		}
	}
	return n, err
}

func TestMultipathTransfer(t *testing.T) {
	t.Run("reset during reused PUT", func(t *testing.T) { transfer(t, false, false) })
	t.Run("pin changed at reuse", func(t *testing.T) { transfer(t, true, false) })
	t.Run("OS revokes a stalled route", func(t *testing.T) { transfer(t, false, true) })
}

// Mimic a black-holed route where writing a large body blocks until Close.
type stalledSocket struct {
	net.Conn
	stalled chan struct{}
	resumed chan struct{}
	closed  chan struct{}
	written int
}

func (c *stalledSocket) Write(p []byte) (int, error) {
	if c.written >= 512<<10 {
		close(c.stalled)
		<-c.closed
		close(c.resumed)
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Write(p)
	c.written += n
	return n, err
}

func (c *stalledSocket) Close() error {
	close(c.closed)
	return c.Conn.Close()
}

func transfer(t *testing.T, revoke, handoff bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	m, listener := setupPaths(t, ctx, revoke || handoff)
	stalled := make(chan struct{})
	resumed := make(chan struct{})
	switched := make(chan struct{}, 1)
	certA, err := ts.LoadIdentity(filepath.Join(t.TempDir(), "sender"))
	if err != nil {
		t.Fatal(err)
	}
	certB, err := ts.LoadIdentity(filepath.Join(t.TempDir(), "receiver"))
	if err != nil {
		t.Fatal(err)
	}
	var revoked atomic.Bool
	var validations, routes [2]atomic.Int32
	var paths []Path
	for i, l := range m.listeners {
		paths = append(paths, Path{Name: []string{"primary", "secondary"}[i],
			Dial: func(ctx context.Context, id string) (net.Conn, error) {
				raw, err := (&net.Dialer{}).DialContext(ctx, "tcp4", l.Addr().String())
				if handoff && i == 0 && err == nil {
					return &stalledSocket{Conn: raw, stalled: stalled, resumed: resumed, closed: make(chan struct{})}, nil
				}
				return raw, err
			},
			Validate: func(ctx context.Context, id string, c net.Conn) error {
				if c.RemoteAddr().String() != l.Addr().String() || id != "receiver" {
					return ts.ErrUntrusted
				}
				validations[i].Add(1)
				if revoke {
					revoked.Store(true)
				}
				return ctx.Err()
			},
		})
	}
	s, err := New("receiver", true, paths...)
	if handoff {
		s, err = NewWithPolicy("receiver", true, Policy{Adaptive: true}, paths...)
	}
	if err != nil {
		t.Fatal(err)
	}
	incoming := make(chan ts.Event, 32)
	b, err := ts.New(ts.Config{
		ReceiveDir: t.TempDir(), Certificate: certB, MaxStreams: 2,
		Pin:      func(string) string { return ts.Fingerprint(certA) },
		Dial:     func(context.Context, string) (net.Conn, error) { return nil, ts.ErrUntrusted },
		Identify: func(context.Context, net.Conn) (string, error) { return "sender", nil },
		Event: func(ev ts.Event) {
			if ev.Type != "progress" {
				incoming <- ev
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- b.Serve(listener) }()
	defer func() {
		b.Close()
		if err := <-served; err != nil {
			t.Error(err)
		}
	}()
	var final ts.Event
	a, err := ts.New(ts.Config{
		Certificate: certA, MaxStreams: 2, Dial: s.Dial, ValidateReuse: s.ValidateReuse, OnBlockACK: s.OnBlockACK,
		Pin: func(id string) string {
			if revoked.Load() || id != "receiver" {
				return ts.Fingerprint(certA)
			}
			return ts.Fingerprint(certB)
		},
		Identify: func(context.Context, net.Conn) (string, error) { return "", ts.ErrUntrusted },
		OnRoute: func(peer string, c net.Conn, outgoing bool) {
			switch s.Name(c) {
			case "primary":
				routes[0].Add(1)
			case "secondary":
				routes[1].Add(1)
				if handoff {
					select {
					case <-resumed:
						select {
						case switched <- struct{}{}:
						default:
						}
					default:
					}
				}
			default:
				t.Error("unmapped route")
			}
		},
		Event: func(ev ts.Event) {
			if ev.Type == "progress" && ev.Outgoing {
				final = ev
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	f, err := os.Create(filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	w := io.MultiWriter(f, h)
	for i := range 24 {
		if _, err := w.Write(bytes.Repeat([]byte{byte(i)}, 1<<20)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Write([]byte("last bytes")); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- a.SendOpenFile(ctx, "receiver", f, "input.bin", "") }()
	select {
	case offer := <-incoming:
		if offer.Type != "offer" {
			t.Fatal(offer)
		}
		if err := b.Accept(offer.ID); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if handoff {
		select {
		case <-stalled:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := s.SetNetwork("primary", Network{}); err != nil {
			t.Fatal(err)
		}
		// Bound time to unblock the revoked write and start another
		// request on the surviving route. File I/O, host hooks and final
		// verification have the independent whole-transfer deadline.
		select {
		case <-switched:
		case <-time.After(3 * time.Second):
			t.Fatalf("no secondary request after stalled write released: %+v", s.Stats())
		}
	}
	select {
	case err = <-finished:
	case <-ctx.Done():
		t.Fatalf("transfer incomplete: %v, routes %+v", ctx.Err(), s.Stats())
	}
	t.Logf("raw bytes %d/%d, reuse validations %d/%d, retries %d, routes %+v", m.bytes[0].Load(), m.bytes[1].Load(), validations[0].Load(), validations[1].Load(), final.Retries, s.Stats())
	for i, p := range s.Stats() {
		if p.Active != 0 || m.bytes[i].Load() < 256<<10 || routes[i].Load() == 0 {
			t.Fatal("missing route or leaked connection", i, p, err)
		}
	}
	if revoke {
		if !revoked.Load() || !errors.Is(err, ts.ErrUntrusted) || final.Done == final.Total && final.Total > 0 {
			t.Fatal("pin change did not stop upload", err, final)
		}
		// Revocation can prevent an authenticated abort. Shut down the
		// receiver to synchronously settle any still-pending offer.
		if closeErr := b.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		select {
		case ev := <-incoming:
			if ev.Type != "cancelled" && ev.Type != "expired" && ev.Type != "failed" {
				t.Fatal(ev)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if final.Done != 24<<20+10 || final.Done != final.Total || final.Retries == 0 || validations[1].Load() == 0 || s.Stats()[1].ACKs == 0 || s.Stats()[1].BytesPerSecond <= 0 {
		t.Fatal(final, s.Stats())
	}
	if handoff {
		if st := s.Stats()[0]; st.Eligible || st.Failures != 0 || st.ACKs != 0 {
			t.Fatal(st)
		}
	} else if validations[0].Load() == 0 || s.Stats()[0].Failures == 0 {
		t.Fatal(s.Stats())
	}
	select {
	case ev := <-incoming:
		if ev.Type != "received" {
			t.Fatal(ev)
		}
		got, err := os.Open(ev.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer got.Close()
		verified := sha256.New()
		if _, err := io.Copy(verified, got); err != nil || !bytes.Equal(verified.Sum(nil), h.Sum(nil)) {
			t.Fatal("digest mismatch", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
