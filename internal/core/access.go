package core

import (
	"context"
	"strings"
)

// AccessRequest describes a proposed transfer, without message contents, local
// paths or credentials. Outgoing follows payload direction, including Drive
// responses. Pin identifies the peer's certificate. Names and media types
// are untrusted metadata. Batch size is the aggregate plaintext byte count.
//
// For "sync", Name is the agreed plan ID and Size is zero at handshake.
// For "drive-write", Name is the logical share and Size is the file size.
// Otherwise Kind is an Event kind, "drive" (Name is a snapshot ID or "catalog") or
// "drive-publish" (Name is the common top-level directory, empty for an
// individual snapshot or mixed roots). Size is -1 for Drive and 0 for Wi-Fi
// credentials whose length is not disclosed during negotiation.
type AccessRequest struct {
	PeerID, Pin, Kind, Name, MIME string
	Size                          int64
	Outgoing                      bool
}

func (e *Engine) allowed(a AccessRequest) bool {
	return e.cfg.Authorize == nil || e.cfg.Authorize(a)
}

func (m message) access(peer, pin string, outgoing bool) AccessRequest {
	if m.original != nil {
		return *m.original
	}
	size := m.Total
	if m.Kind == "text" || m.Kind == "link" {
		size = int64(m.Size)
	}
	return AccessRequest{PeerID: peer, Pin: pin, Kind: m.Kind, Name: m.Name, MIME: m.MIME, Size: size, Outgoing: outgoing}
}

func (e *Engine) admits(o *offer) bool {
	return e.allowed(o.meta.access(o.peer, o.pin, false))
}

// Carry only the original offer metadata through retries, not the manifest
// or source handles. A block's wire length is not the transfer's size.
type uploadPolicyKey struct{}

func (e *Engine) withUpload(ctx context.Context, peer string, m message) context.Context {
	if e.cfg.Authorize == nil {
		return ctx
	}
	return context.WithValue(ctx, uploadPolicyKey{}, m.access(peer, ctx.Value(expectedPin{}).(string), true))
}

func (e *Engine) driveAllowed(peer, pin, kind, name string, outgoing bool) bool {
	return e.allowed(AccessRequest{PeerID: peer, Pin: pin, Kind: kind, Name: name, Size: -1, Outgoing: outgoing})
}

func publicationRoot(items []Item) string {
	root, _, _ := strings.Cut(items[0].Name, "/")
	for _, x := range items {
		first, _, sub := strings.Cut(x.Name, "/")
		if first != root || !sub && !x.Dir {
			return ""
		}
	}
	return root
}

// Locally pinned snapshots have no engine. Online readers need at least one
// still authorized mirror even for a hit on an immutable local extent.
func (r *RemoteDrive) canRead() bool {
	if r.e == nil {
		return true
	}
	for _, p := range r.peers {
		if r.e.cfg.Pin(p.id) == p.pin && r.e.driveAllowed(p.id, p.pin, "drive", r.id, false) {
			return true
		}
	}
	return false
}

// checkLocked drops e.mu across the host callback. The caller must recheck
// ownership and state after return. Snapshot the original policy before a concurrent subset decision.
func (e *Engine) checkLocked(o *offer) bool {
	if e.cfg.Authorize == nil {
		return true
	}
	request := o.meta.access(o.peer, o.pin, false)
	e.mu.Unlock()
	defer e.mu.Lock()
	return e.allowed(request) && e.cfg.Pin(o.peer) == o.pin
}

// payloadAllowedLocked runs before admitting a PUT. A racing close, expiry or
// replacement must never inherit a decision made for the original offer.
func (e *Engine) payloadAllowedLocked(peer, id string) bool {
	if e.cfg.Authorize == nil {
		return true
	}
	o := e.pending[id]
	if o == nil || o.peer != peer || !o.accepted {
		return false
	}
	allowed := e.checkLocked(o)
	if e.pending[id] != o || o.cancelled || e.ctx.Err() != nil {
		return false
	}
	if !allowed {
		if o.abort != nil {
			o.cancelled = true
			o.abort()
		} else {
			e.expireLocked(id, o, "cancelled")
		}
	}
	return allowed
}
