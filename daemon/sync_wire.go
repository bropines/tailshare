package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/internal/core"
)

const (
	inviteOK      byte = 1
	inviteCrossed byte = 2
	inviteBusy    byte = 3
)

var errInviteBusy = errors.New("sync lane busy before manifest")

// Only a local, approved and already running profile can wake an idle
// plan. Paused and quarantined plans are not remotely resumable.
func (s *Service) receiveSync(parent context.Context, peer, pin string, c net.Conn) error {
	if !s.started.Load() || !s.beginWork() {
		return ts.ErrClosed
	}
	defer s.endWork()
	var header [56]byte
	if _, err := io.ReadFull(c, header[:1]); err != nil {
		return err
	}
	n := int(header[0])
	if n < 1 || n > 55 {
		return ts.ErrProtocol
	}
	if _, err := io.ReadFull(c, header[:n]); err != nil {
		return err
	}
	var t *syncTask
	for _, candidate := range s.sync.tasks {
		p := candidate.plan
		if p.ID == string(header[:n]) && p.TwoWay != nil && p.Peer == peer && p.Pin == pin {
			t = candidate
			break
		}
	}
	if t == nil {
		return ts.ErrRejected
	}
	auth, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if err := s.syncAllowed(auth, t.plan); err != nil {
		return err
	}
	s.sync.mu.Lock()
	s.mu.Lock()
	offline := s.offline
	s.mu.Unlock()
	if offline || s.ctx.Err() != nil {
		s.sync.mu.Unlock()
		return ts.ErrClosed
	}
	// If both peers dial concurrently, keep the connection initiated by the
	// lower certificate fingerprint. Never run two merges against one root.
	if s.sync.active == t && t.invite != nil && len(t.invite) == 0 && t.record.State == "running" {
		if ts.Fingerprint(s.cfg.Engine.Certificate) < pin {
			s.sync.mu.Unlock()
			_, err := c.Write([]byte{inviteCrossed})
			return err
		}
		invite, done := t.invite, t.done
		stop := context.AfterFunc(parent, t.stop)
		defer stop()
		invite <- c
		s.sync.mu.Unlock()
		select {
		case <-done:
			return nil
		case <-parent.Done():
			return parent.Err()
		}
	}
	if t.record.State != "idle" && t.record.State != "pending" {
		s.sync.mu.Unlock()
		return ts.ErrBusy
	}
	if s.sync.active != nil {
		s.sync.mu.Unlock()
		_, err := c.Write([]byte{inviteBusy})
		return err
	}
	ctx, ok := s.startSyncLocked(t, false)
	if ok {
		stop := context.AfterFunc(parent, t.stop)
		defer stop()
	}
	s.sync.mu.Unlock()
	if !ok {
		return ts.ErrFile
	}
	s.runSync(ctx, t, c)
	return nil
}

func (s *Service) treeConn(ctx context.Context, t *syncTask, incoming net.Conn) (net.Conn, bool, error) {
	if incoming != nil {
		return incoming, false, nil
	}
	p := t.plan
	c, err := core.OpenSync(ctx, s.engine, p.Peer, p.Pin)
	if err != nil {
		return nil, false, err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if _, err = c.Write(append([]byte{byte(len(p.ID))}, p.ID...)); err != nil {
		c.Close()
		return nil, false, err
	}
	var status [1]byte
	_, err = io.ReadFull(c, status[:])
	if err != nil {
		c.Close()
		return nil, false, err
	}
	s.sync.mu.Lock()
	invite := t.invite
	if status[0] == inviteOK {
		t.invite = nil
	}
	s.sync.mu.Unlock()
	if status[0] == inviteOK {
		return c, true, nil
	}
	c.Close()
	if status[0] == inviteBusy {
		return nil, false, errInviteBusy
	}
	if status[0] != inviteCrossed || ts.Fingerprint(s.cfg.Engine.Certificate) < p.Pin {
		return nil, false, ts.ErrProtocol
	}
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case other := <-invite:
		s.sync.mu.Lock()
		t.invite = nil
		s.sync.mu.Unlock()
		return other, false, nil
	case <-timer.C:
		return nil, false, ts.ErrBusy
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

type treeSession struct {
	*Service
	t      *syncTask
	ctx    context.Context
	c      net.Conn
	first  bool
	resume bool
}

func (x treeSession) round(send, receive func() error) error {
	if !x.first {
		send, receive = receive, send
	}
	if err := send(); err != nil {
		return err
	}
	return receive()
}

func (x treeSession) exchangeManifest(local treeManifest) (treeManifest, error) {
	var other treeManifest
	const limit = 12 << 20
	err := x.round(func() error {
		// A legacy initiator sends the original manifest. Only echo a
		// resume offer when that initiator has opted in as well.
		if !x.first {
			local.Resume = local.Resume && other.Resume
		}
		b, err := json.Marshal(local)
		if err != nil || len(b) > limit {
			return ts.ErrFile
		}
		if err = x.treeAllowed(x.ctx, x.t); err != nil {
			return err
		}
		// Policy may have changed during the scan or remote manifest read.
		for name, f := range local.Files {
			if err = x.syncFileAllowed(x.ctx, x.t, name, f.Bytes, true); err != nil {
				return err
			}
		}
		if err = binary.Write(x.c, binary.BigEndian, uint32(len(b))); err != nil {
			return err
		}
		_, err = x.c.Write(b)
		return err
	}, func() error {
		var size uint32
		if err := binary.Read(x.c, binary.BigEndian, &size); err != nil {
			return err
		}
		if size == 0 || size > limit {
			return ts.ErrProtocol
		}
		b := make([]byte, size)
		if _, err := io.ReadFull(x.c, b); err != nil {
			return err
		}
		if !boundedManifest(b) || json.Unmarshal(b, &other) != nil || len(other.Files) > syncTreeMax {
			return ts.ErrProtocol
		}
		canonical, err := json.Marshal(other)
		if err != nil || !bytes.Equal(b, canonical) {
			return ts.ErrProtocol
		}
		return nil
	})
	return other, err
}

// Require both peers to endorse exactly the same tree at each barrier.
func (x treeSession) barrier(phase, digest string) error {
	token := []byte(phase + digest)
	return x.round(func() error {
		if err := x.treeAllowed(x.ctx, x.t); err != nil {
			return err
		}
		_, err := x.c.Write(token)
		return err
	}, func() error {
		got := make([]byte, len(token))
		if _, err := io.ReadFull(x.c, got); err != nil {
			return err
		}
		if !bytes.Equal(token, got) {
			return ts.ErrProtocol
		}
		return nil
	})
}

func (x treeSession) copyBlob(src io.Reader, dst io.Writer, b treeBlob, out bool, buf []byte, offset int64, h hash.Hash) error {
	for left := b.file.Bytes - offset; left > 0; {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		x.c.SetDeadline(time.Now().Add(2 * time.Minute))
		n, err := src.Read(buf[:min(int64(len(buf)), left)])
		if n == 0 || err != nil && !(err == io.EOF && int64(n) == left) {
			return ts.ErrFile
		}
		if err = x.syncFileAllowed(x.ctx, x.t, b.path, b.file.Bytes, out); err != nil {
			return err
		}
		if count, err := dst.Write(buf[:n]); err != nil || count != n {
			return ts.ErrFile
		}
		h.Write(buf[:n])
		left -= int64(n)
	}
	d, _ := x.ctx.Deadline()
	x.c.SetDeadline(d)
	if fmt.Sprintf("%x", h.Sum(nil)) != b.file.SHA {
		return ts.ErrFile
	}
	return nil
}

// Snapshot and verify each outgoing version before exposing its first byte.
// A concurrent local edit must not change the user's approved payload.
func (x treeSession) sendBlob(b treeBlob, buf []byte) error {
	if err := x.syncFileAllowed(x.ctx, x.t, b.path, b.file.Bytes, true); err != nil {
		return err
	}
	root, err := treeRoot(x.t)
	if err != nil {
		return err
	}
	defer root.Close()
	rel := filepath.FromSlash(b.path)
	tmp, err := os.CreateTemp(x.cfg.OutboxDir, ".sync-payload-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	prefix := new(syncPrefix)
	prefix.h = sha256.New()
	if x.resume && b.file.Bytes > 0 {
		if err = prefix.read(x.c, b.file.Bytes); err != nil {
			return err
		}
	}
	var dst io.Writer = tmp
	if prefix.offset > 0 {
		dst = io.MultiWriter(tmp, prefix)
	}
	if _, err = treeRead(x.ctx, root, rel, b.file, buf, dst); err != nil {
		return err
	}
	if !prefix.matches() {
		prefix.offset = 0
		prefix.h.Reset()
	}
	paced, release, err := core.SyncUpload(x.ctx, x.engine, io.NewSectionReader(tmp, prefix.offset, b.file.Bytes-prefix.offset))
	if err != nil {
		return err
	}
	defer release()
	if x.resume && b.file.Bytes > 0 {
		if err = x.syncFileAllowed(x.ctx, x.t, b.path, b.file.Bytes, true); err != nil {
			return err
		}
		if err = binary.Write(x.c, binary.BigEndian, prefix.offset); err != nil {
			return err
		}
	}
	return x.copyBlob(paced, x.c, b, true, buf, prefix.offset, prefix.h)
}

func (s *Service) exchangeTrees(ctx context.Context, t *syncTask, previous map[string]string, incoming net.Conn) (map[string]string, error) {
	c, first, err := s.treeConn(ctx, t, incoming)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if !first {
		if _, err = c.Write([]byte{inviteOK}); err != nil {
			return nil, err
		}
	}
	d, _ := ctx.Deadline()
	c.SetDeadline(d)
	x := treeSession{Service: s, t: t, ctx: ctx, c: c, first: first}
	mine, err := s.scanTree(ctx, t)
	if err != nil {
		return nil, err
	}
	local := treeManifest{Base: treeDigest(previous), Limit: t.plan.MaxBytes, Delete: t.plan.TwoWay.Delete, Files: mine,
		Resume: t.plan.TwoWay.Resume && (!first || core.SyncPartialCapable(c))}
	remote, err := x.exchangeManifest(local)
	if err != nil {
		return nil, err
	}
	x.resume = local.Resume && remote.Resume
	if first && remote.Resume && !local.Resume {
		return nil, ts.ErrProtocol
	}
	next, conflicts, err := reconcileTrees(local, remote, previous)
	if err != nil {
		return nil, err
	}
	send := treeDelta(mine, remote.Files, next)
	receive := treeDelta(remote.Files, mine, next)
	// Keep aggregate ACL limits live across consent, transfer and commit.
	var totals treeTotals
	for _, b := range send {
		totals.send += b.file.Bytes
	}
	for name, f := range next {
		if mine[name] != f {
			totals.receive += f.Bytes
		}
	}
	ctx = context.WithValue(ctx, treeTotalsKey{}, totals)
	x.ctx = ctx
	if err = preflightHistory(ctx, t, mine, next); err != nil {
		return nil, err
	}
	if err = s.confirmTrees(ctx, t, mine, next, send, conflicts); err != nil {
		return nil, err
	}
	digest := treeDigest(next)
	if x.resume {
		digest = syncDigest("partial2/" + digest)
	}
	if err = x.barrier("approve", digest); err != nil {
		return nil, err
	}
	var parts *core.SyncPartials
	if x.resume {
		parts, err = x.partialStore()
		if err != nil {
			return nil, err
		}
		defer parts.Close()
		keep := make([]core.SyncKeep, 0, len(receive))
		for _, blob := range receive {
			if blob.file.Bytes > 0 {
				keep = append(keep, core.SyncKeep{Name: blob.path, SHA: blob.file.SHA, Size: blob.file.Bytes})
			}
		}
		if err = parts.Prune(ctx, keep); err != nil {
			return nil, err
		}
	}
	var retained, temporary []string
	blobs := map[string]string{}
	defer func() {
		for _, tmp := range temporary {
			os.Remove(tmp)
		}
	}()
	buf := make([]byte, 64<<10)
	err = x.round(func() error {
		for _, b := range send {
			if err := x.sendBlob(b, buf); err != nil {
				return err
			}
		}
		return nil
	}, func() error {
		for _, b := range receive {
			if err := x.syncFileAllowed(ctx, t, b.path, b.file.Bytes, false); err != nil {
				return err
			}
			if parts != nil && b.file.Bytes > 0 {
				path, err := x.receivePartial(parts, b, buf)
				if err != nil {
					return err
				}
				blobs[b.file.SHA] = path
				retained = append(retained, path)
				continue
			}
			tmp, err := os.CreateTemp(s.cfg.OutboxDir, ".sync-payload-")
			if err != nil {
				return err
			}
			blobs[b.file.SHA] = tmp.Name()
			temporary = append(temporary, tmp.Name())
			err = x.copyBlob(c, tmp, b, false, buf, 0, sha256.New())
			closeErr := tmp.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err = x.barrier("staged", digest); err != nil {
		return nil, err
	}
	if err = s.applyTree(ctx, t, mine, next, blobs); err != nil {
		return nil, err
	}
	actual, err := s.scanTree(ctx, t)
	if err != nil || !maps.Equal(actual, next) {
		return nil, ts.ErrFile
	}
	if err = x.barrier("committed", digest); err != nil {
		return nil, err
	}
	for _, path := range retained {
		if err = parts.Discard(path); err != nil {
			return nil, err
		}
	}
	return treeIndex(next), nil
}

// Bound JSON structure before unmarshalling a peer-controlled map. This
// is an allocation guard only. Exact canonical wire bytes are checked after
// decoding, including the absence of duplicate or unknown object keys.
func boundedManifest(data []byte) bool {
	var depth, files, start int
	var quoted, escape bool
	for i, v := range data {
		if quoted {
			if i-start > 6*1024+1 {
				return false
			}
			if escape {
				escape = false
				continue
			}
			if v == '\\' {
				escape = true
			} else if v == '"' {
				quoted = false
			}
			continue
		}
		switch v {
		case '"':
			quoted = true
			start = i
		case '[', ']':
			return false
		case '{':
			depth++
			if depth > 3 {
				return false
			}
		case '}':
			depth--
			if depth < 0 {
				return false
			}
		case ':':
			if depth == 2 {
				files++
				if files > syncTreeMax {
					return false
				}
			}
		}
	}
	return !quoted && depth == 0
}
