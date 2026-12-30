package routes

import (
	"errors"
	"net"
	"reflect"
	"sync"

	ts "github.com/bropines/tailshare"
)

const maxPaths = 8

// Merge takes ownership of one to eight distinct listeners on success.
// Their accepted connections, including local and remote addresses, pass
// unchanged to one Engine.Serve. Addr reports the first listener's address.
// An Accept error retires that path. After all paths retire, Accept returns
// their joined errors. Close interrupts pending accepts, closes unclaimed
// connections and waits for all workers. The caller still owns connections
// already returned from Accept.
func Merge(listeners ...net.Listener) (net.Listener, error) {
	if len(listeners) == 0 || len(listeners) > maxPaths {
		return nil, ts.ErrProtocol
	}
	seen := map[net.Listener]bool{}
	for _, l := range listeners {
		if l == nil {
			return nil, ts.ErrProtocol
		}
		v := reflect.ValueOf(l)
		switch v.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Func, reflect.Chan, reflect.Slice:
			if v.IsNil() {
				return nil, ts.ErrProtocol
			}
		}
		if v.Comparable() {
			if seen[l] {
				return nil, ts.ErrProtocol
			}
			seen[l] = true
		}
	}
	m := &merged{
		listeners: append([]net.Listener(nil), listeners...),
		addr:      listeners[0].Addr(),
		ready:     make(chan net.Conn),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	var wg sync.WaitGroup
	failures := make([]error, len(listeners))
	wg.Add(len(listeners))
	for i, l := range m.listeners {
		go func() {
			defer wg.Done()
			failures[i] = m.pump(l)
		}()
	}
	go func() {
		wg.Wait()
		m.acceptErr = errors.Join(failures...)
		close(m.ready)
		close(m.done)
	}()
	return m, nil
}

type merged struct {
	listeners           []net.Listener
	addr                net.Addr
	ready               chan net.Conn
	stop, done          chan struct{}
	once                sync.Once
	acceptErr, closeErr error
}

func (m *merged) Addr() net.Addr { return m.addr }

func (m *merged) pump(l net.Listener) error {
	for {
		select {
		case <-m.stop:
			return net.ErrClosed
		default:
		}
		c, err := l.Accept()
		if err != nil {
			if c != nil {
				c.Close()
			}
			return err
		}
		if c == nil {
			return ts.ErrProtocol
		}
		select {
		case m.ready <- c:
		case <-m.stop:
			c.Close()
			return net.ErrClosed
		}
	}
}

func (m *merged) Accept() (net.Conn, error) {
	select {
	case <-m.stop:
		return nil, net.ErrClosed
	case c, ok := <-m.ready:
		select {
		case <-m.stop:
			if ok {
				c.Close()
			}
			return nil, net.ErrClosed
		default:
		}
		if !ok {
			return nil, m.acceptErr
		}
		return c, nil
	}
}

func (m *merged) Close() error {
	m.once.Do(func() {
		close(m.stop)
		for _, l := range m.listeners {
			if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				m.closeErr = errors.Join(m.closeErr, err)
			}
		}
		<-m.done
	})
	return m.closeErr
}
