package core

import (
	"context"
	"encoding/base64"
	"fmt"
)

// BatchEntry is untrusted display metadata. Never use Name as a local path.
type BatchEntry struct {
	Name, MIME string
	Size       int64
	Dir        bool
}

// BatchItems returns a copy in wire order and whether AcceptSelection is
// available. Call from the host event loop, not synchronously from Event.
func (e *Engine) BatchItems(id string) ([]BatchEntry, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, o := range e.pending {
		if o.localID != id || o.accepted || o.meta.Kind != "batch" {
			continue
		}
		out := make([]BatchEntry, len(o.meta.Entries))
		for i, en := range o.meta.Entries {
			out[i] = BatchEntry{en.Name, en.MIME, en.Total, en.Dir}
		}
		return out, o.meta.selectable, nil
	}
	return nil, false, ErrOffer
}

// AcceptSelection accepts exactly these indices. Directories do not imply
// descendants. Required parent directories are created automatically.
func (e *Engine) AcceptSelection(id string, indices []int) error {
	if len(indices) == 0 || len(indices) > 4096 {
		return ErrOffer
	}
	return e.decide(id, true, indices, nil)
}
func selected(m message, indices []int) (message, error) {
	if !m.selectable || m.Kind != "batch" || len(indices) == 0 {
		return message{}, ErrOffer
	}
	bits := make([]byte, (len(m.Entries)+7)/8)
	for _, i := range indices {
		if i < 0 || i >= len(m.Entries) || chosen(bits, i) {
			return message{}, ErrOffer
		}
		bits[i/8] |= 1 << uint(i%8)
	}
	return filterBatch(m, bits), nil
}
func chosen(bits []byte, i int) bool { return bits[i/8]&(1<<uint(i%8)) != 0 }
func filterBatch(m message, bits []byte) message {
	m.selection = bits
	list := m.Entries
	m.Entries = nil
	m.Total = 0
	for i, en := range list {
		if chosen(bits, i) {
			m.Entries = append(m.Entries, en)
			m.Total += en.Total
		}
	}
	m.Name = fmt.Sprintf("%d items", len(m.Entries))
	return m
}
func (m *message) readSelection(h string) error {
	if h == "" {
		return nil
	}
	n := len(m.Entries)
	if !m.selectable || m.Kind != "batch" || n == 0 || len(h) > 684 {
		return ErrProtocol
	}
	bits, err := base64.StdEncoding.Strict().DecodeString(h)
	if err != nil || len(bits) != (n+7)/8 || n%8 != 0 && bits[len(bits)-1]>>uint(n%8) != 0 {
		return ErrProtocol
	}
	*m = filterBatch(*m, bits)
	if len(m.Entries) == 0 {
		return ErrProtocol
	}
	return nil
}

type selectableKey struct{}

// SendSelectableBatch permits the receiver to select a subset. On success
// the result lists exactly the delivered entries. Legacy peers can accept
// the complete batch. Ordinary SendBatch always requires all entries.
func (e *Engine) SendSelectableBatch(ctx context.Context, peer string, items []Item) ([]string, error) {
	var names []string
	err := e.sendBatch(context.WithValue(ctx, selectableKey{}, &names), peer, items, nil)
	if err != nil {
		return nil, err
	}
	return names, nil
}
