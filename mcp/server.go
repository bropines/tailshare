// Package mcp exposes a principal-bound extension backend to an MCP client.
// It opens no listener and advertises only tools.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/bropines/tailshare/extensions"
)

const (
	maxInput  = 16 << 10
	maxOutput = 512 << 10
	maxActive = 4
	maxIDs    = 8192
	version   = "2025-11-25"
)

type object = map[string]any

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var (
	parseError     = &rpcError{-32700, "Parse error"}
	invalidRequest = &rpcError{-32600, "Invalid request"}
	unknownMethod  = &rpcError{-32601, "Method not found"}
	invalidParams  = &rpcError{-32602, "Invalid params"}
	internalError  = &rpcError{-32603, "Internal error"}
	notReady       = &rpcError{-32002, "Not initialized"}
	busy           = &rpcError{-32000, "Server busy"}
)

type server struct {
	ctx               context.Context
	stop              context.CancelCauseFunc
	backend           extensions.Backend
	out               io.Writer
	write             sync.Mutex
	negotiated, ready bool
	seen              map[any]bool
	mu                sync.Mutex
	active            map[any]context.CancelFunc
	workers           sync.WaitGroup
}

// Serve takes ownership of in. Use the same duplex connection for in and
// out after local authentication, or an input whose Close interrupts Read.
// A separate output must permit cancellation by the host. Backend methods
// may run concurrently and must observe context cancellation. EOF cancels
// outstanding requests. Never share a backend across different principals.
func Serve(ctx context.Context, in io.ReadCloser, out io.Writer, backend extensions.Backend) error {
	if ctx == nil || in == nil || out == nil || backend == nil {
		return errors.New("mcp: missing session dependency")
	}
	ctx, stop := context.WithCancelCause(ctx)
	s := &server{ctx: ctx, stop: stop, out: out, backend: backend, seen: make(map[any]bool), active: make(map[any]context.CancelFunc)}
	closed := make(chan struct{})
	context.AfterFunc(ctx, func() { defer close(closed); _ = in.Close() })
	r := bufio.NewReaderSize(in, maxInput)
	for ctx.Err() == nil {
		line, err := r.ReadSlice('\n')
		if err != nil {
			if err == io.EOF && len(line) != 0 {
				err = io.ErrUnexpectedEOF
			}
			stop(err)
			break
		}
		s.handle(line)
	}
	<-closed
	s.workers.Wait()
	if err := context.Cause(ctx); err != io.EOF {
		return err
	}
	return nil
}

func (s *server) reply(id, result any, fault *rpcError) {
	s.respond(s.ctx, id, result, fault)
}

func (s *server) respond(ctx context.Context, id, result any, fault *rpcError) {
	s.write.Lock()
	defer s.write.Unlock()
	if s.ctx.Err() != nil || ctx.Err() == context.Canceled {
		return
	}
	// The previous response can occupy the writer until our own deadline.
	if ctx.Err() == context.DeadlineExceeded {
		fault = internalError
	}
	reply := object{"jsonrpc": "2.0", "id": id}
	if fault != nil {
		reply["error"] = fault
	} else {
		reply["result"] = result
	}
	b, err := json.Marshal(reply)
	if err != nil || len(b) >= maxOutput {
		b, _ = json.Marshal(object{"jsonrpc": "2.0", "id": id, "error": internalError})
	}
	if w, ok := s.out.(net.Conn); ok {
		if err := w.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			s.stop(err)
			return
		}
	}
	n, err := s.out.Write(append(b, '\n'))
	if err == nil && n != len(b)+1 {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.stop(err)
	}
}

func (s *server) handle(line []byte) {
	req, fault := decode(line)
	if fault != nil {
		s.reply(nil, nil, fault)
		return
	}
	if req.id == nil {
		switch req.method {
		case "notifications/initialized":
			if s.negotiated {
				s.ready = true
			}
		case "notifications/cancelled":
			if id := requestID(req.params["requestId"]); id != nil {
				s.mu.Lock()
				if cancel := s.active[id]; cancel != nil {
					cancel()
				}
				s.mu.Unlock()
			}
		}
		return
	}
	id := req.id
	if s.seen[id] {
		s.reply(nil, nil, invalidRequest)
		return
	}
	if len(s.seen) >= maxIDs {
		s.stop(errors.New("mcp: session request limit"))
		return
	}
	s.seen[id] = true
	switch req.method {
	case "initialize":
		if s.negotiated {
			s.reply(id, nil, invalidRequest)
			return
		}
		p := req.params
		v := text(p["protocolVersion"])
		info := fields(p["clientInfo"])
		if v == "" || fields(p["capabilities"]) == nil || text(info["name"]) == "" || text(info["version"]) == "" {
			s.reply(id, nil, invalidParams)
			return
		}
		switch v {
		case "2025-06-18", "2025-03-26":
		default:
			v = version
		}
		s.negotiated = true
		s.reply(id, object{"protocolVersion": v, "serverInfo": object{"name": "tailshare", "version": "1.0.0-beta.1"}, "capabilities": object{"tools": object{"listChanged": false}}}, nil)
	case "ping":
		s.reply(id, object{}, nil)
	case "tools/list", "tools/call":
		if !s.ready {
			s.reply(id, nil, notReady)
			return
		}
		s.start(req)
	default:
		s.reply(id, nil, unknownMethod)
	}
}

func (s *server) start(req request) {
	s.mu.Lock()
	if len(s.active) >= maxActive {
		s.mu.Unlock()
		s.reply(req.id, nil, busy)
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	s.active[req.id] = cancel
	s.mu.Unlock()
	s.workers.Go(func() {
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.active, req.id)
			s.mu.Unlock()
		}()
		result, fault := run(ctx, s.backend, req)
		s.respond(ctx, req.id, result, fault)
	})
}
