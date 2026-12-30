package agent

import (
	"context"
	"encoding/json"
	"net"
	"time"

	"github.com/bropines/tailshare/extensions"
	"github.com/bropines/tailshare/mcp"
)

// Serve returns a daemon.Access.ServeAgent callback. The principal is always
// the authenticated certificate fingerprint, never client-supplied metadata.
func Serve(registry *extensions.Registry) func(context.Context, string, net.Conn) error {
	return ServeAudited(registry, nil)
}

// Record intentionally omits arguments, results, errors and file paths.
// Success indicates that a tool returned a result, not a delivery receipt.
type Record struct {
	Principal, ID string
	Version       int
	Start         time.Time
	Duration      time.Duration
	Success       bool
}

// ServeAudited reports dispatched calls, including denied consent. The
// callback must be concurrent-safe and return promptly. Malformed requests
// and unknown tool names are rejected at the protocol boundary.
func ServeAudited(registry *extensions.Registry, log func(Record)) func(context.Context, string, net.Conn) error {
	if registry == nil {
		return nil
	}
	return func(ctx context.Context, pin string, c net.Conn) error {
		b := registry.Bind(pin)
		if log != nil {
			b = audited{b, pin, log}
		}
		return mcp.Serve(ctx, c, c, b)
	}
}

type audited struct {
	extensions.Backend
	principal string
	log       func(Record)
}

func (a audited) Call(ctx context.Context, id string, v int, args json.RawMessage) (json.RawMessage, error) {
	start := time.Now()
	result, err := a.Backend.Call(ctx, id, v, args)
	a.log(Record{a.principal, id, v, start, time.Since(start), err == nil})
	return result, err
}
