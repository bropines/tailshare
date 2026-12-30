package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Partial is an idle local transfer. Done is a hint until revalidated against
// the authenticated sender. Key is opaque, local to this inbox.
type Partial struct {
	Key, Name, Kind string
	Done, Total     int64
}
type pieceMap struct {
	BlockSize int64 `json:",omitempty"`
	Partial
	Bits []byte
}

func (p *pieceMap) has(i int) bool {
	return i >= 0 && i/8 < len(p.Bits) && p.Bits[i/8]&(1<<uint(i%8)) != 0
}
func (p *pieceMap) mark(i int)    { p.Bits[i/8] |= 1 << uint(i%8) }
func pieceCount(list []entry) int { return piecesFor(list, chunkSize) }
func piecesFor(list []entry, unit int64) int {
	count := 0
	for _, en := range list {
		count += int((en.Total + unit - 1) / unit)
	}
	return count
}
func (e *Engine) piecePath(o *offer) string {
	id := o.meta.SHA256
	if o.meta.ResumeKey != "" {
		id = "fast:" + o.meta.ResumeKey
	}
	if o.meta.Kind == "batch" {
		m, _ := json.Marshal(o.meta.Entries)
		id = "batch:" + digest(m)
	}
	key := digest([]byte("pieces2\x00" + Fingerprint(e.cfg.Certificate) + "\x00" + o.peer + "\x00" + o.pin + "\x00" + id))
	return filepath.Join(e.cfg.ReceiveDir, "."+key+".pieces")
}
func pieceKey(path string) string {
	return strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "."), ".pieces")
}
func readMap(path string) (p pieceMap, err error) {
	f := path + ".map"
	st, err := os.Lstat(f)
	if err != nil {
		return p, err
	}
	if !st.Mode().IsRegular() || st.Size() > 65536 {
		return p, ErrFile
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return p, err
	}
	if json.Unmarshal(b, &p) != nil || p.Key != pieceKey(path) || p.Total < 0 || p.Total > 1<<40 || p.Done < 0 || p.Done > p.Total || !safeName(p.Name) || (p.Kind != "batch" && p.Kind != "file" && p.Kind != "image") {
		return pieceMap{}, ErrFile
	}
	return p, nil
}
func (p pieceMap) save(path string) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	// writing[path] serializes snapshots and cleanup. Use a deterministic
	// sibling so a crash cannot leave anonymous temp files in the inbox.
	tmp := path + ".map.tmp"
	if err := removeTempMap(path); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if ce := f.Close(); err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path+".map")
}

// Existing directory trees may only contain paths authorized by this exact
// manifest. Reject links and extra files before opening any member.
func checkTree(path string, list []entry) error {
	allowed := map[string]bool{".": true}
	for _, en := range list {
		name := filepath.FromSlash(en.Name)
		allowed[name] = en.Dir
		for d := filepath.Dir(name); d != "."; d = filepath.Dir(d) {
			allowed[d] = true
		}
	}
	return filepath.WalkDir(path, func(p string, de os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(path, p)
		dir, ok := allowed[rel]
		if err != nil || !ok || dir != de.IsDir() || !dir && !de.Type().IsRegular() {
			return ErrFile
		}
		return nil
	})
}
func (e *Engine) setupPieces(o *offer, s *reception) error {
	m := o.meta
	list := m.Entries
	if !s.batch {
		list = []entry{{Total: m.Total, SHA256: m.SHA256}}
	}
	prev, err := readMap(s.part)
	unit := m.unit()
	if m.blockBytes != 0 && err == nil && prev.Total == m.Total && prev.Kind == m.Kind {
		unit = chunkSize
		if validBlockSize(prev.BlockSize, m.Total) {
			unit = prev.BlockSize
		}
	}
	bits := make([]byte, (piecesFor(list, unit)+7)/8)
	p := pieceMap{Partial: Partial{Key: pieceKey(s.part), Name: m.Name, Kind: m.Kind, Total: m.Total}, Bits: bits}
	if unit != chunkSize {
		p.BlockSize = unit
	}
	if err == nil && prev.Total == m.Total && prev.Kind == m.Kind {
		if prev.BlockSize == p.BlockSize && len(prev.Bits) == len(bits) {
			s.available = prev.Bits
		} else if !s.batch && m.ResumeKey != "" && unit == chunkSize {
			// A legacy sender cannot negotiate the saved smaller unit.
			s.available = coarseCandidates(prev)
		}
	}
	if s.batch {
		if err := os.Mkdir(s.part, 0700); err != nil {
			if !os.IsExist(err) {
				return err
			}
			if err = checkTree(s.part, list); err != nil {
				return err
			}
		}
	}
	ordinal := 0
	for _, en := range list {
		if s.ctx.Err() != nil {
			return ErrClosed
		}
		path := s.part
		if s.batch {
			path = filepath.Join(path, filepath.FromSlash(en.Name))
			dir := filepath.Dir(path)
			if en.Dir {
				dir = path
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
		}
		t := target{ordinal: ordinal, path: path, total: en.Total, hash: en.SHA256}
		if !en.Dir {
			st, err := os.Lstat(path)
			if os.IsNotExist(err) {
				f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
				if err != nil {
					return err
				}
				if err = f.Close(); err != nil {
					return err
				}
			} else if err != nil || !st.Mode().IsRegular() {
				return ErrFile
			} else if st.Size() > en.Total {
				if err = os.Truncate(path, en.Total); err != nil {
					return err
				}
			}
			t.status = make([]byte, (en.Total+unit-1)/unit)
		}
		ordinal += len(t.status)
		s.targets = append(s.targets, t)
	}
	// Preserve old candidates across a second interruption. Each bit is only
	// a hint and requires a fresh per-block digest check before being credited.
	copy(p.Bits, s.available)
	if s.available != nil {
		for _, t := range s.targets {
			for k := range t.status {
				if p.has(t.ordinal + k) {
					p.Done += min(unit, t.total-int64(k)*unit)
				}
			}
		}
	}
	s.ev.BlockBytes = unit
	s.pieces = &p
	s.last = time.Now()
	s.sample = speedSample{start: s.last}
	return p.save(s.part)
}
func (s *reception) snapshot() pieceMap {
	p := *s.pieces
	p.Bits = append([]byte(nil), p.Bits...)
	return p
}

var discardCause = errors.New("explicit remote discard")

func WithDiscardOnCancel(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, stop := context.WithCancelCause(parent)
	return ctx, func() { stop(discardCause) }
}
func (e *Engine) discardUpload(peer, id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.session(peer, id)
	if s == nil || s.pieces == nil || s.commit {
		return "failed"
	}
	o := e.pending[id]
	o.cancelled = true
	o.discard = true
	o.abort()
	return "cancelled"
}
