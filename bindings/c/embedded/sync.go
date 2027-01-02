// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
)

// Plans are fixed when the trusted host opens the engine. A command only
// references a plan by ID and cannot change a folder, a peer or a pin.
type syncConfig struct {
	ID             string `json:"id"`
	Peer           string `json:"peer"`
	Path           string `json:"path"`
	MaxBytes       int64  `json:"max_bytes"`
	TwoWay         bool   `json:"two_way,omitempty"`
	Resume         bool   `json:"resume,omitempty"`
	Delete         bool   `json:"delete,omitempty"`
	HistoryBytes   int64  `json:"history_bytes,omitempty"`
	HistoryEntries int    `json:"history_entries,omitempty"`
	Interval       int64  `json:"interval_seconds,omitempty"`
	Timeout        int64  `json:"timeout_seconds,omitempty"`
	BusyRetries    int    `json:"busy_retries,omitempty"`
}

func (s *instance) newDriveEngine(c config, cfg ts.Config) (*ts.Engine, error) {
	if c.Drive == nil || len(c.Drive.Plans) == 0 {
		return ts.New(cfg)
	}
	plans := &daemon.SyncConfig{Allow: func(ctx context.Context, p daemon.SyncPlan) bool {
		return ctx.Err() == nil && s.ctx.Err() == nil && s.pins[p.Peer] == p.Pin && s.policy.Allow(ts.AccessRequest{Kind: "sync", PeerID: p.Peer, Pin: p.Pin, Name: p.ID, Outgoing: true})
	}}
	peers := map[string]string{}
	for _, q := range c.Drive.Plans {
		if q.Interval < 0 || q.Interval > 365*86400 || q.Timeout < 0 || q.Timeout > 86400 {
			return nil, ts.ErrProtocol
		}
		root, err := s.ds.checkedRoot(q.Path, true)
		if err != nil {
			return nil, err
		}
		p := daemon.SyncPlan{ID: q.ID, Peer: q.Peer, Pin: s.pins[q.Peer], Directory: root, MaxBytes: q.MaxBytes, Interval: time.Duration(q.Interval) * time.Second, Timeout: time.Duration(q.Timeout) * time.Second}
		if !plans.Allow(s.ctx, p) {
			return nil, ts.ErrRejected
		}
		if q.TwoWay {
			p.TwoWay = &daemon.TwoWaySync{HistoryBytes: q.HistoryBytes, HistoryEntries: q.HistoryEntries, BusyRetries: q.BusyRetries, Resume: q.Resume, Delete: q.Delete, Confirm: func(ctx context.Context, v daemon.SyncReview) bool { return s.askDrive(ctx, "sync", v) }}
		} else if q.HistoryBytes != 0 || q.HistoryEntries != 0 || q.BusyRetries != 0 || q.Resume || q.Delete {
			return nil, ts.ErrProtocol
		}
		plans.Plans = append(plans.Plans, p)
		peers[q.Peer] = q.Peer
		s.ds.roots = append(s.ds.roots, root)
	}
	// The service needs a locked private work area. Never point it at the
	// user's ordinary Outbox, which has an independent autorun opt-in.
	svc, err := daemon.New(daemon.Config{Engine: cfg, Sync: plans, Peers: peers, ExclusiveProfile: true, OutboxDir: filepath.Join(s.dir, "sync-state"), Quota: 1, Workers: 1})
	if err != nil {
		return nil, err
	}
	s.ds.svc = svc
	return svc.Engine(), nil
}

type backupEntry struct {
	daemon.SyncBackup
	Name string `json:"name"`
}

func backupName(b daemon.SyncBackup) string {
	raw, _ := json.Marshal(b)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *instance) syncCall(r driveRequest) result {
	service := s.ds.svc
	if service == nil {
		return result{Code: "unsupported"}
	}
	var err error
	switch r.Op {
	case "sync_status":
		return driveResult(service.SyncStatus(), nil)
	case "sync_run":
		err = service.NotifySync(r.ID)
	case "sync_pause":
		err = service.PauseSync(r.ID)
	case "sync_resume":
		err = service.ResumeSync(r.ID)
	case "sync_retry":
		err = service.RetrySync(r.ID)
	case "sync_arm":
		err = service.ArmSync(r.ID)
	case "sync_partials":
		rows, err := service.ListSyncPartials(r.ID)
		return drivePage(rows, r.Offset, err)
	case "sync_clear":
		n, err := service.ClearSyncPartials(r.ID)
		return driveResult(map[string]int64{"removed": n}, err)
	case "sync_backups", "sync_delete":
		rows, err := service.ListSyncBackups(r.ID)
		if err != nil {
			return driveResult(nil, err)
		}
		if r.Op == "sync_delete" {
			for _, b := range rows {
				if backupName(b) == r.Name {
					return driveResult(nil, service.DeleteSyncBackup(r.ID, b))
				}
			}
			return driveResult(nil, ts.ErrRejected)
		}
		if r.Offset > int64(len(rows)) {
			return result{Code: "invalid"}
		}
		entries := make([]backupEntry, 0, 64)
		for _, b := range rows[r.Offset:min(r.Offset+64, int64(len(rows)))] {
			entries = append(entries, backupEntry{b, backupName(b)})
		}
		return driveResult(map[string]any{"items": entries, "total": len(rows)}, nil)
	default:
		return result{Code: "invalid"}
	}
	return driveResult(nil, err)
}
