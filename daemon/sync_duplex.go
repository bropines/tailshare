package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	ts "github.com/bropines/tailshare"
)

// TwoWaySync permits the pinned service to request a round even while this
// scheduler is idle. Enable only for a dedicated private folder. Both peers
// must explicitly opt in and use the same plan ID. The initial Allow grant
// covers disclosure of relative names, sizes and content hashes. Confirm
// must approve the exact proposed changes before any payload is exchanged.
type TwoWaySync struct {
	// HistoryBytes and HistoryEntries limit private backups independently
	// of the live tree. Zero defaults to MaxBytes and 4095 respectively.
	// Changing these local limits preserves the journal and existing backups.
	HistoryBytes   int64
	HistoryEntries int
	// BusyRetries is the number of retries before a manifest is exchanged.
	// Zero preserves four retries. Seven allows longer concurrent transfers.
	BusyRetries int
	// Resume retains verified incoming prefixes across interruptions when
	// both endpoints opt in. A retry still requires a new review.
	Resume  bool
	Delete  bool // propagate unchanged deletions only if enabled at both ends
	Confirm func(context.Context, SyncReview) bool
}

// SyncVersion describes the exact content covered by a host decision.
type SyncVersion struct {
	SHA256 string
	Bytes  int64
}

// SyncReview is local to the host. Receive includes local conflict copies.
// Send lists the local source of each distinct blob needed by the peer.
type SyncReview struct {
	ID, Peer, Pin                    string
	Send, Receive, Remove, Conflicts []string
	SendBytes, ReceiveBytes          int64
	// Before and After are isolated snapshots, safe for the host to retain.
	Before, After map[string]SyncVersion
}

func (s *Service) syncFileAllowed(ctx context.Context, t *syncTask, name string, size int64, outgoing bool) error {
	p := t.plan
	if err := s.syncAllowed(ctx, p); err != nil {
		return err
	}
	if size < 0 || size > p.MaxBytes || s.cfg.Engine.MaxFileSize > 0 && size > s.cfg.Engine.MaxFileSize {
		return ts.ErrFile
	}
	if !s.cfg.Engine.Authorize(ts.AccessRequest{Kind: "file", Name: name, MIME: "application/octet-stream", Size: size, PeerID: p.Peer, Pin: p.Pin, Outgoing: outgoing}) {
		return ts.ErrRejected
	}
	return ctx.Err()
}

type treeTotalsKey struct{}
type treeTotals struct{ send, receive int64 }

type treeManifest struct {
	Base   string
	Limit  int64
	Delete bool
	Files  syncTree
	Resume bool `json:",omitempty"`
}

func treeDigest(v any) string {
	data, _ := json.Marshal(v)
	return syncDigest(string(data))
}
func treeIndex(t syncTree) map[string]string {
	index := make(map[string]string, len(t))
	for name, f := range t {
		index[syncDigest(name)] = f.SHA
	}
	return index
}
func treeWithin(t syncTree, limit int64) bool {
	if limit <= 0 || limit > 1<<40 || t.validate() != nil {
		return false
	}
	for _, f := range t {
		if f.Bytes > limit {
			return false
		}
		limit -= f.Bytes
	}
	return true
}

// Only rely on a common ancestor when both endpoints confirmed exactly
// that tree. Missing or divergent journals force the conservative union.
func reconcileTrees(a, b treeManifest, base map[string]string) (syncTree, []string, error) {
	if !treeWithin(a.Files, a.Limit) || !treeWithin(b.Files, b.Limit) || !validPin(b.Base) {
		return nil, nil, ts.ErrProtocol
	}
	if a.Base != b.Base || a.Base != treeDigest(base) {
		base = nil
	}
	all := maps.Clone(a.Files)
	maps.Copy(all, b.Files)

	sizes := map[string]int64{}
	for _, tree := range []syncTree{a.Files, b.Files} {
		for _, f := range tree {
			if n, ok := sizes[f.SHA]; ok && n != f.Bytes {
				return nil, nil, ts.ErrProtocol
			}
			sizes[f.SHA] = f.Bytes
		}
	}
	// The union can contain two full trees. Enforce the negotiated byte
	// limit only on the final result, independently of argument order.
	if all.checkLimit(2<<40) != nil {
		return nil, nil, ts.ErrFile
	}
	next := make(syncTree)
	var conflicts []string
	copies := make(syncTree)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		x, y := a.Files[name], b.Files[name]
		ancestor := base[syncDigest(name)]
		switch {
		case x == y:
			next[name] = x
		case x.SHA == "" || y.SHA == "":
			if !a.Delete || !b.Delete || all[name].SHA != ancestor {
				next[name] = all[name]
			}
		case x.SHA == ancestor:
			next[name] = y
		case y.SHA == ancestor:
			next[name] = x
		default:
			if x.SHA > y.SHA {
				x, y = y, x
			}
			dst := fmt.Sprintf("%s.conflict-%.12s", name, y.SHA)
			for _, files := range []syncTree{a.Files, b.Files} {
				if old, ok := files[dst]; ok && old != y {
					return nil, nil, ts.ErrFile
				}
			}
			next[name] = x
			copies[dst] = y
			conflicts = append(conflicts, name)
		}
	}
	for name, f := range copies {
		if existing, ok := next[name]; ok && existing != f {
			return nil, nil, ts.ErrFile
		}
		next[name] = f
		all[name] = f
	}
	// A conflict file cannot replace a directory, even if all children
	// are deleted this round. Updates are installed before deletions.
	if len(copies) > 0 && all.checkLimit(3<<40) != nil {
		return nil, nil, ts.ErrFile
	}
	if !treeWithin(next, min(a.Limit, b.Limit)) {
		return nil, nil, ts.ErrFile
	}
	return next, conflicts, nil
}

type treeBlob struct {
	path string
	file syncFile
}

// Both sides derive the same hash-ordered wire layout. Paths are never
// supplied by a payload header, only by the validated local snapshot.
func treeDelta(from, to, next syncTree) []treeBlob {
	need := map[string]bool{}
	for _, f := range next {
		need[f.SHA] = true
	}
	for _, f := range to {
		delete(need, f.SHA)
	}
	var result []treeBlob
	for _, name := range slices.Sorted(maps.Keys(from)) {
		f := from[name]
		if need[f.SHA] {
			result = append(result, treeBlob{name, f})
			delete(need, f.SHA)
		}
	}
	slices.SortFunc(result, func(a, b treeBlob) int { return strings.Compare(a.file.SHA, b.file.SHA) })
	return result
}

func (s *Service) confirmTrees(ctx context.Context, t *syncTask, old, next syncTree, send []treeBlob, conflicts []string) error {
	p := t.plan
	review := SyncReview{ID: p.ID, Peer: p.Peer, Pin: p.Pin, Conflicts: conflicts}
	for _, v := range send {
		if err := s.syncFileAllowed(ctx, t, v.path, v.file.Bytes, true); err != nil {
			return err
		}
		review.Send = append(review.Send, v.path)
		review.SendBytes += v.file.Bytes
	}
	for _, name := range slices.Sorted(maps.Keys(next)) {
		f := next[name]
		if f != old[name] {
			if err := s.syncFileAllowed(ctx, t, name, f.Bytes, false); err != nil {
				return err
			}
			review.Receive = append(review.Receive, name)
			review.ReceiveBytes += f.Bytes
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		if _, ok := next[name]; !ok {
			if err := s.syncFileAllowed(ctx, t, name, old[name].Bytes, false); err != nil {
				return err
			}
			review.Remove = append(review.Remove, name)
		}
	}
	if err := s.syncAllowed(ctx, p); err != nil {
		return err
	}
	snapshot := func(t syncTree) map[string]SyncVersion {
		result := make(map[string]SyncVersion, len(t))
		for name, f := range t {
			result[name] = SyncVersion{f.SHA, f.Bytes}
		}
		return result
	}
	review.Before, review.After = snapshot(old), snapshot(next)
	if !p.TwoWay.Confirm(ctx, review) {
		return ts.ErrRejected
	}
	return s.syncAllowed(ctx, p)
}
