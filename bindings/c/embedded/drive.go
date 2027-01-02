// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
)

type driveConfig struct {
	RAM      int64        `json:"ram_bytes,omitempty"`
	Disk     int64        `json:"disk_bytes,omitempty"`
	CAS      int64        `json:"cas_bytes,omitempty"`
	Prefetch bool         `json:"prefetch,omitempty"`
	Plans    []syncConfig `json:"plans,omitempty"`
}

type driveState struct {
	enabled  bool
	roots    []string
	cache    *ts.CacheProfile
	budget   ts.CacheConfig
	casLimit int64
	svc      *daemon.Service
	// One active data operation per handle bounds reader memory. Decisions
	// remain available while a worker is blocked on network or disk.
	gate, syncGate, rights sync.Mutex
	cancelPublication      context.CancelFunc
	reviewMu               sync.Mutex
	prompt                 *driveReview
	writeRoot, readRoot    string
}

type driveRequest struct {
	Op       string `json:"op"`
	ID       string `json:"id"`
	Peer     string `json:"peer"`
	Path     string `json:"path"`
	Name     string `json:"name"`
	Share    string `json:"share"`
	Previous string `json:"previous"`
	Quota    int64  `json:"quota"`
	TTL      int64  `json:"ttl_seconds"`
	Offset   int64  `json:"offset"`
	Length   int64  `json:"length"`
	Allow    *bool  `json:"allow"`
	Offline  bool   `json:"offline"`
	Resume   bool   `json:"resume"`
	Times    bool   `json:"times"`
	Timeout  int64  `json:"timeout_ms"`
}

func (s *instance) setupDrive(c config, _ *ts.Config) error {
	d := c.Drive
	if d == nil {
		return nil
	}
	// The ordinary transfer ACL also supports default ask. Drive reads have
	// no per-read prompt, so require a closed allowlist for this opt-in.
	var policy struct{ Default string }
	if s.policy == nil || json.Unmarshal([]byte(c.ACL), &policy) != nil || policy.Default != "deny" ||
		d.RAM < 0 || d.RAM > 256<<20 || d.Disk < 0 || d.Disk > 1<<40 || d.CAS < 0 || d.CAS > d.Disk || len(d.Plans) > 8 {
		return ts.ErrRejected
	}
	root, err := filepath.EvalSymlinks(s.dir)
	if err != nil {
		return err
	}
	s.ds.roots = []string{root}
	s.ds.enabled = true
	s.ds.casLimit = d.CAS
	s.ds.budget = ts.CacheConfig{RAMBytes: d.RAM, DiskBytes: d.Disk - d.CAS, Prefetch: d.Prefetch && !c.Eco && d.RAM > 0}
	return nil
}

func (s *instance) startDrive(_ config) error {
	if !s.ds.enabled {
		return nil
	}
	if s.ds.budget.DiskBytes+s.ds.casLimit > 0 {
		var err error
		s.ds.cache, err = s.engine.OpenCacheProfile(s.dir, "embedded", s.ds.budget.DiskBytes+s.ds.casLimit)
		if err != nil {
			return err
		}
	}
	if svc := s.ds.svc; svc != nil {
		s.workers.Go(func() { defer s.stop(); _ = svc.Run(s.ctx) })
	}
	return nil
}

// The caller cancels s.ctx first. Closing the engine before waiting on
// data calls also interrupts pending socket reads and approval callbacks.
func (s *instance) closeDrive() {
	d := &s.ds
	if d.svc != nil {
		_ = d.svc.Close()
	} else if d.enabled && s.engine != nil {
		_ = s.engine.Close()
	}
	d.gate.Lock()
	defer d.gate.Unlock()
	if d.cache != nil {
		_ = d.cache.Close()
	}
	if d.svc != nil {
		<-d.svc.ProfileReleased()
	}
}

func driveResult(data any, err error) result {
	if err != nil {
		return result{Code: ts.ErrorCode(err)}
	}
	return result{Code: "ok", Data: data}
}

func drivePage[T any](items []T, offset int64, err error) result {
	if err != nil {
		return driveResult(nil, err)
	}
	if offset < 0 || offset > int64(len(items)) {
		return result{Code: "invalid"}
	}
	end := min(int(offset)+64, len(items))
	rows := items[offset:end]
	if rows == nil {
		rows = []T{}
	}
	return driveResult(map[string]any{"items": rows, "total": len(items)}, nil)
}

func (s *instance) driveCall(op string, data []byte) result {
	d := &s.ds
	var r driveRequest
	if !decode(data, &r) || r.Op != op || r.Timeout < 0 || r.Timeout > 86400000 || r.Offset < 0 {
		return result{Code: "invalid"}
	}
	if !d.enabled {
		return result{Code: "rejected"}
	}
	switch op {
	case "drive_prompt", "drive_decide":
		return d.decision(r)
	case "drive_stop", "drive_revoke":
		d.rights.Lock()
		defer d.rights.Unlock()
		d.writeRoot = ""
		if op == "drive_stop" {
			if d.cancelPublication != nil {
				d.cancelPublication()
			}
			d.readRoot = ""
			s.engine.StopDrive()
		} else {
			s.engine.StopDriveWrites()
		}
		return result{Code: "ok"}
	}
	if strings.HasPrefix(op, "sync_") {
		if !d.syncGate.TryLock() {
			return result{Code: "busy"}
		}
		defer d.syncGate.Unlock()
		return s.syncCall(r)
	}
	if !d.gate.TryLock() {
		return result{Code: "busy"}
	}
	defer d.gate.Unlock()
	if s.ctx.Err() != nil {
		return result{Code: "closed"}
	}
	ctx := s.ctx
	if r.Timeout != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(r.Timeout)*time.Millisecond)
		defer cancel()
	}
	if op == "drive_purge_revoked" || op == "drive_set_limit" {
		if d.cache == nil {
			return result{Code: "unsupported"}
		}
		if op == "drive_purge_revoked" {
			if !validAlias.MatchString(r.Peer) {
				return result{Code: "invalid"}
			}
			return driveResult(nil, d.cache.PurgeRevoked(ctx, r.Peer))
		}
		if r.Quota <= d.casLimit {
			return result{Code: "invalid"}
		}
		if err := d.cache.SetLimit(ctx, r.Quota); err != nil {
			return driveResult(nil, err)
		}
		d.budget.DiskBytes = r.Quota - d.casLimit
		return driveResult(d.cache.Usage(ctx))
	}
	if op == "drive_usage" {
		if d.cache == nil {
			return result{Code: "unsupported"}
		}
		return driveResult(d.cache.Usage(ctx))
	}
	pin := s.pins[r.Peer]
	if pin == "" {
		return result{Code: "untrusted"}
	}
	switch op {
	case "drive_cas_stats", "drive_cas_verify", "drive_cas_clear", "drive_cas_prime", "drive_cas_export", "drive_cas_fetch", "drive_cas_read":
		return s.driveCAS(ctx, r, pin)
	case "drive_grant", "drive_publish":
		if r.TTL < 1 || r.TTL > 86400 || r.Timeout != 0 {
			return result{Code: "invalid"}
		}
		return driveResult(nil, s.publishOrGrant(r, pin))
	case "drive_write", "drive_discard":
		f, err := s.safeSource(r.Path)
		if err != nil {
			return driveResult(nil, err)
		}
		defer f.Close()
		if op == "drive_discard" {
			return driveResult(nil, s.engine.DiscardDriveUpload(ctx, r.Peer, r.Share, r.Name, r.Previous, f))
		}
		send := s.engine.WriteDrive
		if r.Resume {
			send = s.engine.WriteDriveResumable
		}
		sum, err := send(ctx, r.Peer, r.Share, r.Name, r.Previous, f)
		// On a missing final ACK, keep the digest so callers can reconcile.
		return result{Code: ts.ErrorCode(err), Data: map[string]string{"sha256": sum}}
	case "drive_catalog":
		rows, err := s.engine.ListDriveWithTimes(ctx, r.Peer)
		return drivePage(rows, r.Offset, err)
	case "drive_clear", "drive_pins":
		if d.cache == nil {
			return result{Code: "unsupported"}
		}
		if op == "drive_clear" {
			return driveResult(nil, d.cache.ClearPeer(ctx, r.Peer))
		}
		rows, err := d.cache.PinnedEntries(ctx, r.Peer)
		return drivePage(rows, r.Offset, err)
	case "drive_repair", "drive_read", "drive_pin", "drive_fetch":
		return s.readDrive(ctx, r)
	}
	return result{Code: "invalid"}
}

func (s *instance) readDrive(ctx context.Context, r driveRequest) result {
	d := &s.ds
	if r.Op == "drive_read" && (r.Length < 1 || r.Length > 512<<10) {
		return result{Code: "invalid"}
	}
	var reader *ts.SmartReader
	var err error
	if r.Offline {
		if d.budget.DiskBytes == 0 || r.Op != "drive_read" {
			return result{Code: "unsupported"}
		}
		reader, err = d.cache.OpenPinned(ctx, r.Peer, r.ID, d.budget)
	} else {
		if r.Op == "drive_pin" && d.budget.DiskBytes == 0 {
			return result{Code: "unsupported"}
		}
		remote, errOpen := s.engine.OpenDrive(ctx, r.ID, r.Peer)
		if errOpen != nil {
			return driveResult(nil, errOpen)
		}
		if r.Op == "drive_repair" {
			basis, err := s.safeSource(r.Path)
			if err != nil {
				return driveResult(nil, err)
			}
			defer basis.Close()
			path, reused, err := remote.RepairToInbox(ctx, basis)
			return driveResult(map[string]any{"path": path, "reused": reused, "size": remote.Size(), "sha256": remote.SHA256()}, err)
		}
		if r.Op == "drive_fetch" {
			path, err := remote.SaveToInbox(ctx)
			return driveResult(map[string]any{"path": path, "size": remote.Size(), "sha256": remote.SHA256()}, err)
		}
		if d.budget.DiskBytes > 0 {
			reader, err = d.cache.SmartReader(ctx, remote, d.budget)
		} else {
			reader, err = remote.SmartReader(ctx, d.budget)
		}
	}
	if err != nil {
		return driveResult(nil, err)
	}
	defer reader.Close()
	return driveRange(ctx, r, reader)
}

func driveRange(ctx context.Context, r driveRequest, reader *ts.SmartReader) result {
	info := map[string]any{"size": reader.Size(), "sha256": reader.SHA256()}
	if r.Op == "drive_pin" {
		return driveResult(info, reader.PinNamed(ctx, r.Name))
	}
	if r.Offset > reader.Size() {
		return result{Code: "invalid"}
	}
	b := make([]byte, min(r.Length, reader.Size()-r.Offset))
	if len(b) > 0 {
		n, err := reader.ReadAtContext(ctx, b, r.Offset)
		if err != nil {
			return driveResult(nil, err)
		}
		if n != len(b) {
			return result{Code: "file"}
		}
	}
	info["bytes"] = b
	return driveResult(info, nil)
}

func (s *instance) publishOrGrant(r driveRequest, pin string) error {
	d := &s.ds
	ttl := time.Duration(r.TTL) * time.Second
	d.rights.Lock()
	root, err := d.checkedRoot(r.Path, r.Op == "drive_grant")
	if err != nil {
		d.rights.Unlock()
		return err
	}
	if r.Op == "drive_publish" {
		if driveOverlap(root, d.writeRoot) {
			d.rights.Unlock()
			return ts.ErrFile
		}
		if d.cancelPublication != nil {
			d.cancelPublication()
		}
		ctx, cancel := context.WithCancel(s.ctx)
		d.cancelPublication = cancel
		d.readRoot = root
		d.rights.Unlock()
		items, err := s.driveItems(ctx, root)
		if err != nil {
			return err
		}
		publish := s.engine.PublishDrive
		if r.Times {
			publish = s.engine.PublishDriveWithTimes
		}
		return publish(ctx, r.Peer, pin, items, ttl)
	}
	defer d.rights.Unlock()
	if driveOverlap(root, d.readRoot) {
		return ts.ErrFile
	}
	if !s.policy.Allow(ts.AccessRequest{Kind: "drive-write", Name: r.Share, PeerID: r.Peer, Pin: pin}) {
		return ts.ErrRejected
	}
	g := ts.DriveWriteGrant{PeerID: r.Peer, Pin: pin, Share: r.Share, Dir: root, Quota: r.Quota, TTL: ttl, Approve: func(ctx context.Context, o ts.DriveWriteOffer) bool { return s.askDrive(ctx, "write", o) }}
	if r.Resume {
		g.ResumeDir = filepath.Join(s.dir, "drive-resume")
		if err := os.MkdirAll(g.ResumeDir, 0700); err != nil {
			return err
		}
		st, err := os.Lstat(g.ResumeDir)
		if err != nil || !st.IsDir() || !privateAt(g.ResumeDir, st) {
			return ts.ErrFile
		}
	}
	err = s.engine.GrantDriveWrites(s.ctx, g)
	if err == nil {
		d.writeRoot = root
	}
	return err
}
