// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/transport/routes"
)

type controlRequest struct {
	Op        string `json:"op"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Peer      string `json:"peer"`
	Path      string `json:"path"`
	Text      string `json:"text"`
	Allow     bool   `json:"allow"`
	Priority  int    `json:"priority"`
	Samples   int    `json:"samples"`
	Preset    string `json:"preset"`
	Due       int64  `json:"due"`
	Indices   []int  `json:"indices,omitempty"`
	Available *bool  `json:"available,omitempty"`
	Metered   *bool  `json:"metered,omitempty"`
	Offset    int    `json:"offset"`
}

func reply(v any, err error) result {
	if err != nil {
		return result{Code: ts.ErrorCode(err)}
	}
	return result{Code: "ok", Data: v}
}
func page[T any](items []T, start int) (any, error) {
	if start < 0 || start > len(items) {
		return nil, ts.ErrProtocol
	}
	return map[string]any{"total": len(items), "items": items[start:min(start+64, len(items))]}, nil
}
func (s *instance) control(data []byte) result {
	var r controlRequest
	if !decode(data, &r) {
		return result{Code: "invalid"}
	}
	switch r.Op {
	case "accept_selection", "accept_basis", "batch_items":
		s.mu.Lock()
		announced := s.incoming[r.ID]
		s.mu.Unlock()
		if !announced {
			return reply(nil, ts.ErrOffer)
		}
	}
	e := s.engine
	ctx := s.ctx
	dir := filepath.Join(s.dir, "inbox")
	switch r.Op {
	case "capabilities":
		return reply(map[string]any{
			"abi": 1, "features": 2,
			"drive": s.ds.enabled, "sync": s.ds.svc != nil,
			"acl": s.policy != nil, "outbox": s.queue != nil,
			"quic_build": newDatagrams != nil, "quic": s.udp != nil,
			"tsnet_build": openTSNet != nil, "embedded_network": s.network != nil,
			"routes": len(s.paths), "extensions": s.ext.backend != nil,
		}, nil)
	case "network_peers":
		if s.network == nil || s.network.peers == nil {
			return result{Code: "rejected"}
		}
		return s.network.peers(r.Offset)
	case "network_status":
		return reply(s.netStatus(), nil)
	case "activity":
		return reply(e.Activity(), nil)
	case "storage":
		return reply(e.Storage(), nil)
	case "resources":
		return reply(s.budget.Stats(), nil)
	case "resource_update":
		p, ok := map[string]ts.PowerProfile{"auto": ts.PowerAuto, "performance": ts.PowerPerformance, "balanced": ts.PowerBalanced, "eco": ts.PowerEco}[r.Preset]
		if !ok {
			return result{Code: "invalid"}
		}
		return reply(nil, s.budget.SetProfile(p))
	case "resource_thermal":
		l, ok := map[string]ts.ThermalLevel{"normal": ts.ThermalNormal, "warm": ts.ThermalWarm, "hot": ts.ThermalHot, "critical": ts.ThermalCritical}[r.Name]
		if !ok {
			return result{Code: "invalid"}
		}
		return reply(nil, s.budget.SetThermal(l))
	case "resource_pressure":
		l, ok := map[string]ts.MemoryPressure{"normal": ts.MemoryNormal, "low": ts.MemoryLow, "critical": ts.MemoryCritical}[r.Name]
		if !ok {
			return result{Code: "invalid"}
		}
		return reply(nil, s.budget.SetPressure(l, r.Allow))
	case "resource_trim":
		s.budget.Trim()
		return reply(nil, nil)
	case "peer_capabilities":
		return reply(e.PeerCapabilities(ctx, r.Peer))
	case "doctor":
		return reply(e.Doctor(ctx, r.Peer, r.Samples))
	case "probe":
		return reply(nil, e.Probe(ctx, r.Peer))
	case "check_delivery":
		return reply(e.CheckDelivery(ctx, r.Peer, s.pins[r.Peer], r.ID))
	case "partials":
		a, err := ts.ListPartials(dir)
		if err != nil {
			return reply(nil, err)
		}
		return reply(page(a, r.Offset))
	case "partial_clear":
		return reply(ts.ClearPartials(dir))
	case "partial_discard":
		return reply(nil, ts.DiscardPartial(dir, r.ID))
	case "stream_read":
		return s.readStream(r.ID)
	case "batch_items":
		a, b, err := e.BatchItems(r.ID)
		if err != nil {
			return reply(nil, err)
		}
		if r.Offset < 0 || r.Offset > len(a) {
			return result{Code: "invalid"}
		}
		return reply(map[string]any{"items": a[r.Offset:min(len(a), r.Offset+64)], "total": len(a), "selectable": b}, nil)
	case "accept_selection":
		if len(r.Indices) == 0 {
			return result{Code: "invalid"}
		}
		return reply(nil, e.AcceptSelection(r.ID, r.Indices))
	case "accept_basis":
		f, err := s.safeSource(r.Path)
		if err != nil {
			return reply(nil, err)
		}
		if _, dup := s.bases.LoadOrStore(r.ID, f); dup {
			f.Close()
			return reply(nil, ts.ErrBusy)
		}
		if err = e.AcceptWithBasis(r.ID, f); err != nil {
			s.releaseBasis(r.ID)
		}
		return reply(nil, err)
	case "routes", "route_update":
		p := s.paths[r.Peer]
		if p == nil {
			return result{Code: "unsupported"}
		}
		if r.Op == "routes" {
			return reply(p.Stats(), nil)
		}
		if r.Available == nil || r.Metered == nil {
			return result{Code: "invalid"}
		}
		return reply(nil, p.SetNetwork(r.Name, routes.Network{Available: *r.Available, Metered: *r.Metered}))
	case "extension_pending", "extension_reply", "extension_publish", "extension_list", "extension_call", "extension_revoke":
		return s.extension(r)
	case "outbox_list", "outbox_enqueue", "outbox_pause", "outbox_retry", "outbox_remove", "outbox_next", "outbox_run", "outbox_reconcile":
		return s.outbox(r)
	}
	return result{Code: "invalid"}
}
func (s *instance) releaseBasis(id string) {
	if f, ok := s.bases.LoadAndDelete(id); ok {
		f.(*os.File).Close()
	}
}
func (s *instance) sendItems(ctx context.Context, r request, selected *[]string) error {
	items := make([]ts.Item, 0, len(r.Items))
	for _, it := range r.Items {
		x := ts.Item{Name: it.Name, MIME: it.MIME, Dir: it.Dir}
		if !it.Dir {
			if !filepath.IsAbs(it.Path) {
				return ts.ErrFile
			}
			if x.Name == "" {
				x.Name = filepath.Base(it.Path)
			}
			x.Open = func() (*os.File, error) { return s.safeSource(it.Path) }
		}
		items = append(items, x)
	}
	if r.Kind == "bundle" {
		return s.engine.SendBundle(ctx, r.Peer, items, r.Parts)
	}
	if r.Selectable {
		names, err := s.engine.SendSelectableBatch(ctx, r.Peer, items)
		if err == nil {
			*selected = names
		}
		return err
	}
	return s.engine.SendBatch(ctx, r.Peer, items)
}

// Bound in-flight streaming data to one 64 KiB slice per consumer.
// No data is published to disk before final verification.
func (s *instance) consume(ctx context.Context, v ts.Event, src io.Reader) error {
	ch := make(chan []byte)
	s.readers.Store(v.ID, ch)
	defer s.readers.Delete(v.ID)
	defer close(ch)
	for left := v.Total; left > 0; {
		b := make([]byte, min(left, 64<<10))
		if _, err := io.ReadFull(src, b); err != nil {
			return err
		}
		select {
		case ch <- b:
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-time.After(30 * time.Second):
			return context.DeadlineExceeded
		}
		left -= int64(len(b))
	}
	return nil
}
func (s *instance) readStream(id string) result {
	ch, ok := s.readers.Load(id)
	if !ok {
		return result{Code: "pending"}
	}
	select {
	case data, ok := <-ch.(chan []byte):
		if ok {
			return reply(data, nil)
		}
		return result{Code: "closed"}
	case <-s.ctx.Done():
		return result{Code: "closed"}
	case <-time.After(time.Second):
		return result{Code: "timeout"}
	}
}
