package routes

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

type scriptedListener struct {
	addr     net.Addr
	next     func() (net.Conn, error)
	stopped  chan struct{}
	closes   atomic.Int32
	closeErr error
}

func (l *scriptedListener) Addr() net.Addr            { return l.addr }
func (l *scriptedListener) Accept() (net.Conn, error) { return l.next() }
func (l *scriptedListener) Close() error {
	if l.closes.Add(1) == 1 {
		close(l.stopped)
	}
	return l.closeErr
}

func script(port int) *scriptedListener {
	l := &scriptedListener{addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, stopped: make(chan struct{})}
	l.next = func() (net.Conn, error) { <-l.stopped; return nil, net.ErrClosed }
	return l
}

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("listener did not wake up")
	}
	panic("unreachable")
}

func TestMergeInvalidDoesNotTakeOwnership(t *testing.T) {
	l := script(1)
	var typedNil *net.TCPListener
	for _, input := range [][]net.Listener{nil, {l, nil}, {typedNil}, {l, l}, make([]net.Listener, 9)} {
		if m, err := Merge(input...); !errors.Is(err, ts.ErrProtocol) || m != nil {
			t.Fatalf("accepted invalid request %v", err)
		}
	}
	if l.closes.Load() != 0 {
		t.Fatal("invalid configuration closed a listener")
	}
}

func TestMergeBlockedAcceptsAndConcurrentClose(t *testing.T) {
	a, b := script(1), script(2)
	a.closeErr = errors.New("close one")
	b.closeErr = errors.New("close two")
	m, err := Merge(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if m.Addr() != a.Addr() {
		t.Fatal("wrong representative address")
	}
	acceptErrors, closeErrors := make(chan error, 16), make(chan error, 16)
	for range 16 {
		go func() { _, err := m.Accept(); acceptErrors <- err }()
	}
	for range 16 {
		go func() { closeErrors <- m.Close() }()
	}
	for range 16 {
		if err := await(t, acceptErrors); !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
		if err := await(t, closeErrors); !errors.Is(err, a.closeErr) || !errors.Is(err, b.closeErr) {
			t.Fatal(err)
		}
	}
	if a.closes.Load() != 1 || b.closes.Load() != 1 {
		t.Fatal("close called more than once")
	}
}

func TestMergeClosesUnclaimed(t *testing.T) {
	l := script(1)
	host, other := net.Pipe()
	defer other.Close()
	waiting := make(chan struct{})
	l.next = func() (net.Conn, error) { close(waiting); return host, nil }
	m, err := Merge(l)
	if err != nil {
		t.Fatal(err)
	}
	await(t, waiting)
	finished := make(chan error, 1)
	go func() { finished <- m.Close() }()
	if err := await(t, finished); err != nil {
		t.Fatal(err)
	}
	other.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := other.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("pending connection left open", err)
	}
}

func TestMergeRetiresOnlyFailedPath(t *testing.T) {
	a, b := script(1), script(2)
	first, second := errors.New("first"), errors.New("second")
	a.next = func() (net.Conn, error) { return nil, first }
	host, other := net.Pipe()
	defer other.Close()
	defer host.Close()
	var once sync.Once
	b.next = func() (net.Conn, error) {
		var c net.Conn
		once.Do(func() { c = host })
		if c != nil {
			return c, nil
		}
		return nil, second
	}
	list := []net.Listener{a, b}
	m, err := Merge(list...)
	if err != nil {
		t.Fatal(err)
	}
	list[1] = nil // Merge must own its listener slice.
	c, err := m.Accept()
	if err != nil || c != host {
		t.Fatal("lost original connection", err)
	}
	for range 2 {
		if c, err := m.Accept(); c != nil || !errors.Is(err, first) || !errors.Is(err, second) {
			t.Fatal(err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	// Closing listeners must not interrupt a connection handed to a caller.
	other.SetDeadline(time.Now().Add(time.Second))
	go other.Write([]byte{7})
	var data [1]byte
	if _, err := io.ReadFull(c, data[:]); err != nil || data[0] != 7 {
		t.Fatal(err)
	}
}

func TestMergeMalformedAccept(t *testing.T) {
	l := script(1)
	l.next = func() (net.Conn, error) { return nil, nil }
	m, err := Merge(l)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if c, err := m.Accept(); c != nil || !errors.Is(err, ts.ErrProtocol) {
		t.Fatal(err)
	}
}
