// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"io"
	"os"

	ts "github.com/bropines/tailshare"
)

// driveCAS is only called with the data gate held. CacheProfile enforces
// a single disk quota across all peers, snapshot pins and CAS scopes.
func (s *instance) driveCAS(ctx context.Context, r driveRequest, pin string) result {
	d := &s.ds
	if d.cache == nil || d.casLimit == 0 {
		return result{Code: "unsupported"}
	}
	if r.Offline || r.Op == "drive_cas_read" && (r.Length < 1 || r.Length > 512<<10) {
		return result{Code: "invalid"}
	}
	// Local operations such as Stats and Prime do not consult the Drive ACL
	// in the Go API. Apply it here too, before even opening a peer's scope.
	if !s.policy.Allow(ts.AccessRequest{Kind: "drive", PeerID: r.Peer, Pin: pin, Name: r.ID, Size: -1}) {
		return driveResult(nil, ts.ErrRejected)
	}
	store, err := d.cache.OpenCAS(ctx, r.Peer, d.casLimit)
	if err != nil {
		return driveResult(nil, err)
	}
	defer store.Close()
	switch r.Op {
	case "drive_cas_stats":
		return driveResult(store.Stats(), nil)
	case "drive_cas_clear":
		return driveResult(nil, store.Clear())
	case "drive_cas_verify":
		n, err := store.Verify(ctx)
		return driveResult(map[string]any{"removed": n, "stats": store.Stats()}, err)
	case "drive_cas_prime":
		f, err := s.safeSource(r.Path)
		if err != nil {
			return driveResult(nil, err)
		}
		defer f.Close()
		id, err := store.Prime(ctx, f)
		return driveResult(map[string]any{"id": id, "stats": store.Stats()}, err)
	case "drive_cas_export":
		dir, err := d.checkedRoot(r.Path, true)
		if err != nil {
			return driveResult(nil, err)
		}
		d.rights.Lock()
		overlap := driveOverlap(dir, d.readRoot) || driveOverlap(dir, d.writeRoot)
		d.rights.Unlock()
		if overlap {
			return driveResult(nil, ts.ErrFile)
		}
		f, err := store.Export(ctx, r.ID, dir)
		if err != nil {
			return driveResult(nil, err)
		}
		path := f.Name()
		if err = f.Sync(); err != nil {
			f.Close()
			os.Remove(path)
			return driveResult(nil, err)
		}
		if err = f.Close(); err != nil {
			os.Remove(path)
			return driveResult(nil, err)
		}
		return driveResult(map[string]any{"path": path, "stats": store.Stats()}, nil)
	case "drive_cas_fetch", "drive_cas_read":
		remote, err := s.engine.OpenDrive(ctx, r.ID, r.Peer)
		if err != nil {
			return driveResult(nil, err)
		}
		budget := d.budget
		budget.DiskBytes = 0
		reader, err := remote.SmartReaderWithCAS(ctx, budget, store)
		if err != nil {
			return driveResult(nil, err)
		}
		defer reader.Close()
		if r.Op == "drive_cas_read" {
			return driveRange(ctx, r, reader)
		}
		reused, err := reader.Fetch(ctx, io.Discard, nil)
		return driveResult(map[string]any{"sha256": reader.SHA256(), "size": reader.Size(), "reused": reused, "stats": store.Stats()}, err)
	}
	return result{Code: "invalid"}
}
