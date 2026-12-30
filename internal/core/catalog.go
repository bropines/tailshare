package core

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"sort"
	"sync"
	"time"
)

// DriveEntry.Name is a portable relative display path, never a local path.
type DriveEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Dir  bool   `json:"dir"`
}

const maxCatalog = 900 << 10

type catalogFile struct {
	d    *Drive
	open func() (*os.File, error)
}
type catalog struct {
	ctx             context.Context
	stop            context.CancelFunc
	peer, pin, root string
	files           map[string]catalogFile
	index           []byte
}
type publication struct {
	sync.Mutex
	active *catalog
}

func validCatalog(rows []DriveEntry, limit int64) error {
	if len(rows) < 1 || len(rows) > 4096 {
		return ErrFile
	}
	entries := make([]entry, len(rows))
	for i, r := range rows {
		en := entry{Name: r.Name, Total: r.Size, SHA256: r.ID, Dir: r.Dir}
		if !r.Dir {
			en.MIME = "application/octet-stream"
		}
		entries[i] = en
	}
	_, err := validateBatch(entries, limit)
	return err
}

// PublishDrive publishes a read-only snapshot for one pinned reader. The host
// keeps Item.Open callbacks available until StopDrive or cancellation of ctx.
// A new publication replaces the previous one, including while indexing.
func (e *Engine) PublishDrive(ctx context.Context, peer, pin string, items []Item, ttl time.Duration) error {
	if len(items) == 0 || len(items) > 4096 || ttl <= 0 || ttl > 24*time.Hour {
		return ErrFile
	}
	if peer == "" || !validDigest(pin) || e.cfg.Pin(peer) != pin {
		return ErrUntrusted
	}
	root := publicationRoot(items)
	if !e.driveAllowed(peer, pin, "drive-publish", root, true) {
		return ErrRejected
	}
	c := &catalog{peer: peer, pin: pin, root: root}
	c.ctx, c.stop = context.WithTimeout(ctx, ttl)
	pub := &e.pub
	pub.Lock()
	if old := pub.active; old != nil {
		old.stop()
	}
	pub.active = c
	pub.Unlock()
	stop := context.AfterFunc(e.ctx, c.stop)
	context.AfterFunc(c.ctx, func() {
		stop()
		pub.Lock()
		if pub.active == c {
			pub.active = nil
		}
		pub.Unlock()
	})
	ok := false
	defer func() {
		if !ok {
			c.stop()
		}
	}()
	files := map[string]catalogFile{}
	rows := make([]DriveEntry, 0, len(items))
	count := 0
	for _, item := range items {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		row := DriveEntry{Name: item.Name, Dir: item.Dir}
		if !item.Dir {
			open := item.Open
			if open == nil {
				info, err := os.Lstat(item.Path)
				if err != nil || !info.Mode().IsRegular() {
					return ErrFile
				}
				open = func() (*os.File, error) {
					f, err := os.Open(item.Path)
					if err != nil {
						return nil, err
					}
					if st, err := f.Stat(); err != nil || !os.SameFile(info, st) {
						f.Close()
						return nil, ErrFile
					}
					return f, nil
				}
			}
			f, err := open()
			if err != nil {
				return err
			}
			d, err := NewDrive(c.ctx, f, map[string]string{peer: pin})
			f.Close()
			if err != nil {
				return err
			}
			count += len(d.parts)
			if count > maxExtents {
				return ErrFile
			}
			d.file = nil
			row.ID, row.Size = d.id, d.total
			files[d.id] = catalogFile{d, open}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	if err := validCatalog(rows, e.cfg.MaxFileSize); err != nil {
		return err
	}
	data, err := json.Marshal(rows)
	if err != nil || len(data) > maxCatalog {
		return ErrFile
	}
	if !e.driveAllowed(peer, pin, "drive-publish", root, true) {
		return ErrRejected
	}
	if e.cfg.Pin(peer) != pin {
		return ErrUntrusted
	}
	pub.Lock()
	defer pub.Unlock()
	if pub.active != c || c.ctx.Err() != nil || e.ctx.Err() != nil {
		return ErrClosed
	}
	c.files, c.index = files, data
	ok = true
	return nil
}

// StopDrive revokes the dynamic publication, leaving ordinary transfers alone.
func (e *Engine) StopDrive() {
	p := &e.pub
	p.Lock()
	defer p.Unlock()
	if p.active != nil {
		p.active.stop()
		p.active = nil
	}
}
func (e *Engine) ListDrive(ctx context.Context, peer string) ([]DriveEntry, error) {
	p := drivePeer{peer, e.targetPin(ctx, peer)}
	if peer == "" || !validDigest(p.pin) {
		return nil, ErrUntrusted
	}
	r := RemoteDrive{e: e, id: "catalog"}
	data, err := r.get(ctx, p, "index", maxCatalog)
	if err != nil {
		return nil, err
	}
	var rows []DriveEntry
	if json.Unmarshal(data, &rows) != nil || validCatalog(rows, e.cfg.MaxFileSize) != nil {
		return nil, ErrProtocol
	}
	return rows, nil
}
func (e *Engine) catalogRequest(conn net.Conn, peer, pin, id, key string) (*catalog, *Drive, []byte, func()) {
	p := &e.pub
	p.Lock()
	c := p.active
	if c == nil || c.ctx.Err() != nil || c.peer != peer || c.pin != pin || c.index == nil {
		p.Unlock()
		return nil, nil, nil, nil
	}
	item, exists := c.files[id]
	index := c.index
	p.Unlock()
	if !exists && (id != "catalog" || key != "index") {
		return nil, nil, nil, nil
	}
	if !e.driveAllowed(peer, pin, "drive-publish", c.root, true) || !e.driveAllowed(peer, pin, "drive", id, true) {
		return nil, nil, nil, nil
	}
	stop := context.AfterFunc(c.ctx, func() { conn.Close() })
	if !exists {
		return c, nil, index, func() { stop() }
	}
	f, err := item.open()
	if err != nil {
		stop()
		return nil, nil, nil, nil
	}
	d := *item.d
	d.file = f
	return c, &d, nil, func() { stop(); f.Close() }
}
