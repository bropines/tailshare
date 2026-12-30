package core

import (
	"context"
	"net"
	"sort"
	"time"
)

// DoctorReport is safe to export without identifiers, paths, payloads,
// addresses, timestamps, credentials or arbitrary host error strings.
type DoctorReport struct {
	Transport      string         `json:"transport,omitempty"`
	MeanDialMicros int64          `json:"mean_dial_us"`
	MeanTLSMicros  int64          `json:"mean_tls_us"`
	Version        int            `json:"version"`
	Code           string         `json:"code"`
	Samples        int            `json:"samples"`
	MedianMicros   int64          `json:"median_us"`
	P95Micros      int64          `json:"p95_us"`
	Peer           Capabilities   `json:"capabilities"`
	Resources      *ResourceStats `json:"resources,omitempty"`
	Hint           string         `json:"hint,omitempty"`
}

type probeTraceKey struct{}
type probeTrace struct {
	dial, tls time.Duration
	transport string
}

func (t *probeTrace) record(c net.Conn, started time.Time) {
	t.tls = time.Since(started)
	switch c.RemoteAddr().(type) {
	case *net.TCPAddr:
		t.transport = "tcp"
	case *net.UDPAddr:
		t.transport = "udp"
	default:
		t.transport = "adapter"
	}
}

// Doctor performs 1..10 sequential authenticated hello exchanges.
// Timing includes connection establishment and local policy checks.
// It neither offers content nor estimates bandwidth from small probes.
func (e *Engine) Doctor(ctx context.Context, peer string, samples int) (DoctorReport, error) {
	report := DoctorReport{Version: 1}
	if samples < 1 || samples > 10 || peer == "" {
		report.Code = ErrorCode(ErrProtocol)
		return report, ErrProtocol
	}
	var times []time.Duration
	var err error
	for range samples {
		start := time.Now()
		var caps Capabilities
		var trace probeTrace
		caps, err = e.PeerCapabilities(context.WithValue(ctx, probeTraceKey{}, &trace), peer)
		if err != nil {
			break
		}
		report.MeanDialMicros += trace.dial.Microseconds()
		report.MeanTLSMicros += trace.tls.Microseconds()
		if report.Transport == "" {
			report.Transport = trace.transport
		} else if report.Transport != trace.transport {
			report.Transport = "mixed"
		}
		times = append(times, time.Since(start))
		report.Peer = caps
	}
	report.Code = ErrorCode(err)
	if n := len(times); n > 0 {
		sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
		report.Samples = n
		report.MeanDialMicros /= int64(n)
		report.MeanTLSMicros /= int64(n)
		report.MedianMicros = times[(n-1)/2].Microseconds()
		report.P95Micros = times[(95*n-1)/100].Microseconds()
	}
	if b := e.cfg.Resources; b != nil {
		st := b.Stats()
		report.Resources = &st
		switch {
		case st.Thermal >= ThermalHot:
			report.Hint = "thermal"
		case st.Pressure != MemoryNormal:
			report.Hint = "memory_pressure"
		case st.HashWaiters > 0:
			report.Hint = "hash_queue"
		case st.BufferWaiters > 0:
			report.Hint = "buffer_queue"
		}
	}
	return report, err
}
