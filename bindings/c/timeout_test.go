//go:build cgo && (linux || darwin || windows)

package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestTimeoutReleasesClientSlot(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	s := &session{conn: client, send: make(chan struct{}, 1), pending: make(map[uint64]chan []byte), done: make(chan struct{})}
	defer s.stop()
	go s.receive()
	r := bufio.NewReader(peer)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peer.SetDeadline(time.Now().Add(5 * time.Second))
	const count = 40
	for i := 1; i <= count; i++ {
		short, stop := context.WithCancel(ctx)
		done := make(chan int, 1)
		go func() { _, rc := s.call(short, []byte(`{"method":"storage"}`)); done <- rc }()
		_, err := r.ReadString('\n')
		stop()
		if rc := <-done; rc != timeout || err != nil {
			t.Fatal(rc, err)
		}
		s.mu.Lock()
		pending := len(s.pending)
		s.mu.Unlock()
		if pending != 0 {
			t.Fatal("timeout left a pending call", pending)
		}
	}
	// Replies to timed out calls may arrive in any order.
	for i := count; i > 0; i-- {
		if _, err := fmt.Fprintf(peer, "{\"v\":1,\"id\":%d,\"code\":\"ok\"}\n", i); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		if _, err := r.ReadString('\n'); err == nil {
			fmt.Fprintf(peer, "{\"v\":1,\"id\":%d,\"code\":\"ok\"}\n", count+1)
		}
	}()
	if _, rc := s.call(ctx, []byte(`{"method":"storage"}`)); rc != ok {
		t.Fatal(rc)
	}
}
