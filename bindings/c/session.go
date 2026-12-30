package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/ipc"
	"github.com/bropines/tailshare/transport/local"
)

const (
	ok = iota
	invalid
	closed
	auth
	transport
	timeout
	busy
)

const maxID = 1<<53 - 1

type session struct {
	conn      net.Conn
	send      chan struct{}
	mu        sync.Mutex
	sequence  uint64
	pending   map[uint64]chan []byte
	abandoned map[uint64]struct{} // expired calls awaiting late replies
	done      chan struct{}
	once      sync.Once
}

// Numeric handles never expose Go pointers to C. A closed handle cannot
// accidentally address a newly opened session.
var sessions = struct {
	sync.Mutex
	next uint64
	open map[uint64]*session
}{open: make(map[uint64]*session)}

func lookup(id uint64) *session {
	sessions.Lock()
	defer sessions.Unlock()
	return sessions.open[id]
}

func openSession(ctx context.Context, endpoint string, pem []byte, pin string) (uint64, int) {
	if len(endpoint) == 0 || len(endpoint) > 4096 || !utf8.ValidString(endpoint) || strings.ContainsRune(endpoint, 0) || len(pin) != 64 || len(pem) == 0 || len(pem) > 64<<10 {
		return 0, invalid
	}
	client, err := tls.X509KeyPair(pem, pem)
	if err != nil || len(client.Certificate) != 1 {
		return 0, auth
	}
	c, err := local.Dial(ctx, endpoint)
	if err != nil {
		if ctx.Err() != nil {
			return 0, timeout
		}
		return 0, transport
	}
	secure, err := daemon.Authenticate(ctx, c, client, pin)
	if err != nil {
		if ctx.Err() != nil {
			return 0, timeout
		}
		return 0, auth
	}
	sessions.Lock()
	defer sessions.Unlock()
	if len(sessions.open) >= 32 || sessions.next == ^uint64(0) {
		secure.Close()
		return 0, busy
	}
	s := &session{conn: secure, send: make(chan struct{}, 1), pending: make(map[uint64]chan []byte), done: make(chan struct{})}
	sessions.next++
	sessions.open[sessions.next] = s
	go s.receive()
	return sessions.next, ok
}

func closeSession(id uint64) int {
	sessions.Lock()
	s := sessions.open[id]
	delete(sessions.open, id)
	sessions.Unlock()
	if s == nil {
		return closed
	}
	s.stop()
	return ok
}

func (s *session) stop() {
	s.once.Do(func() { close(s.done); s.conn.Close() })
}

func (s *session) receive() {
	defer s.stop()
	r := bufio.NewReaderSize(s.conn, ipc.MaxLine)
	for {
		line, err := r.ReadSlice('\n')
		if err != nil || len(line) > ipc.MaxLine || !utf8.Valid(line) || bytes.ContainsAny(line[:len(line)-1], "\r\n\x00") {
			return
		}
		var envelope struct {
			V    int    `json:"v"`
			ID   uint64 `json:"id"`
			Code string `json:"code"`
		}
		if json.Unmarshal(line, &envelope) != nil || envelope.V != ipc.Version || envelope.Code == "" {
			return
		}
		s.mu.Lock()
		ch := s.pending[envelope.ID]
		delete(s.pending, envelope.ID)
		_, expired := s.abandoned[envelope.ID]
		delete(s.abandoned, envelope.ID)
		s.mu.Unlock()
		if expired {
			continue
		}
		if ch == nil {
			return
		}
		ch <- bytes.Clone(line)
	}
}

// Decode just the caller-owned subset of the v1 envelope. Reject duplicate
// keys, ID injection and malformed calls before they can end other requests.
func parameters(raw []byte) (map[string]any, bool) {
	raw = bytes.TrimSuffix(raw, []byte{'\n'})
	if len(raw) == 0 || len(raw) > ipc.MaxLine || bytes.ContainsAny(raw, "\r\n\x00") || !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return nil, false
	}
	args := map[string]any{}
	for dec.More() {
		key, err := dec.Token()
		k, isString := key.(string)
		if err != nil || !isString || args[k] != nil {
			return nil, false
		}
		value, err := dec.Token()
		if err != nil {
			return nil, false
		}
		switch k {
		case "method", "peer", "handle", "operation", "epoch":
			text, valid := value.(string)
			if !valid || text == "" || len(text) > 64 {
				return nil, false
			}
			if k != "method" && !token(text) || (k == "operation" || k == "epoch") && !ipc.ValidOperation(text) {
				return nil, false
			}
			args[k] = text
		case "target", "revision", "offset":
			num, valid := value.(json.Number)
			if !valid {
				return nil, false
			}
			n, err := strconv.ParseUint(num.String(), 10, 53)
			if err != nil || k != "revision" && n == 0 || k == "offset" && n >= ipc.MaxJobs {
				return nil, false
			}
			args[k] = n
		default:
			return nil, false
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	method, _ := args["method"].(string)
	n := len(args)
	switch method {
	case "storage", "resources", "session.info":
		return args, n == 1
	case "state.snapshot":
		return args, n == 1 || n == 4 && args["epoch"] != nil && args["revision"] != nil && args["offset"] != nil
	case "state.watch":
		return args, n == 3 && args["epoch"] != nil && args["revision"] != nil
	case "jobs.snapshot":
		return args, n == 1 || n == 3 && args["revision"] != nil && args["offset"] != nil
	case "jobs.watch":
		return args, n == 2 && args["revision"] != nil
	case "job.get", "diagnostics":
		return args, n == 2 && args["handle"] != nil
	case "peer.capabilities":
		return args, n == 2 && args["peer"] != nil
	case "cancel":
		return args, n == 2 && args["target"] != nil
	case "host.drive", "host.transport", "host.limits", "host.accept", "host.reject", "host.enqueue", "host.cancel", "host.pause", "host.reconcile", "host.retry":
		return args, (n == 3 || method == "host.enqueue" && n == 4 && args["operation"] != nil) && args["peer"] != nil && args["handle"] != nil
	}
	return nil, false
}

func token(s string) bool {
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (s *session) call(ctx context.Context, raw []byte) ([]byte, int) {
	args, valid := parameters(raw)
	if !valid {
		return nil, invalid
	}
	select {
	case <-s.done:
		return nil, closed
	case <-ctx.Done():
		return nil, timeout
	case s.send <- struct{}{}:
	}
	ch, status := s.dispatch(ctx, args)
	id := s.sequence // captured while the wire-order token is still ours
	<-s.send
	if status != ok {
		return nil, status
	}
	select {
	case reply := <-ch:
		return reply, ok
	case <-s.done:
		select {
		case reply := <-ch:
			return reply, ok
		default:
			return nil, closed
		}
	case <-ctx.Done():
		// Retain just the ID so one late response is accepted and drained.
		// Release the call slot now. A broken server that never responds
		// cannot grow this set indefinitely.
		s.mu.Lock()
		if s.pending[id] == ch {
			delete(s.pending, id)
			if s.abandoned == nil {
				s.abandoned = make(map[uint64]struct{})
			}
			if len(s.abandoned) >= 256 {
				s.mu.Unlock()
				s.stop()
				return nil, timeout
			}
			s.abandoned[id] = struct{}{}
		}
		s.mu.Unlock()
		return nil, timeout
	}
}

// The send token serializes allocation and wire order only. A long watch
// cannot hold up an enqueue, status request or cancellation on another thread.
func (s *session) dispatch(ctx context.Context, args map[string]any) (chan []byte, int) {
	if ctx.Err() != nil {
		return nil, timeout
	}
	select {
	case <-s.done:
		return nil, closed
	default:
	}
	if s.sequence >= maxID {
		return nil, closed
	}
	id := s.sequence + 1
	if target, has := args["target"].(uint64); has && target >= id {
		return nil, invalid
	}
	args["id"] = id
	args["v"] = ipc.Version
	line, err := json.Marshal(args)
	if err != nil || len(line) >= ipc.MaxLine {
		return nil, invalid
	}
	ch := make(chan []byte, 1)
	s.mu.Lock()
	if len(s.pending) >= 34 {
		s.mu.Unlock()
		return nil, busy
	}
	s.pending[id] = ch
	s.sequence = id
	s.mu.Unlock()
	deadline, _ := ctx.Deadline()
	if err = s.conn.SetWriteDeadline(deadline); err != nil {
		s.stop()
		return nil, transport
	}
	line = append(line, '\n')
	if n, err := s.conn.Write(line); err != nil || n != len(line) {
		s.stop()
		if ctx.Err() != nil {
			return nil, timeout
		}
		return nil, transport
	}
	return ch, ok
}
