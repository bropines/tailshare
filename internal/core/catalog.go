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

// TimedDriveEntry extends the display catalog without changing DriveEntry
// or snapshot IDs. ModifiedMS is a UTC Unix timestamp in milliseconds.
// A nil value means the publisher did not disclose a time. Never use a
// remote clock to authorize a write, resolve conflicts or verify freshness.
type TimedDriveEntry struct {
	DriveEntry
	ModifiedMS *int64 `json:"modifiedMS,omitempty"`
}

const maxCatalog = 900 << 10
const maxTimedCatalog = maxCatalog + 4096*40

type catalogFile struct {
	d    *Drive
	open func() (*os.File, error)
}
type catalog struct {
	ctx             context.Context
	stop            context.CancelFunc
	peer, pin, root string
	files           map[string]catalogFile
	index, timed    []byte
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
	return e.publishDrive(ctx, peer, pin, items, ttl, false)
}

// PublishDriveWithTimes opts into publishing file modification times to
// this pinned peer. Legacy readers continue to receive the original catalog.
func (e *Engine) PublishDriveWithTimes(ctx context.Context, peer, pin string, items []Item, ttl time.Duration) error {
	return e.publishDrive(ctx, peer, pin, items, ttl, true)
}

func (e *Engine) publishDrive(ctx context.Context, peer, pin string, items []Item, ttl time.Duration, withTimes bool) error {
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
	modified := map[string]*int64{}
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
			var stamp time.Time
			if withTimes {
				st, err := f.Stat()
				if err != nil {
					f.Close()
					return err
				}
				stamp = st.ModTime().UTC()
			}
			d, err := NewDrive(c.ctx, f, map[string]string{peer: pin})
			if withTimes && err == nil && !stamp.IsZero() {
				st, ex := f.Stat()
				if ex != nil || !st.ModTime().Equal(stamp) || st.Size() != d.total {
					f.Close()
					return ErrFile
				}
				if stamp.Year() >= 1 && stamp.Year() <= 9999 {
					m := stamp.UnixMilli()
					modified[item.Name] = &m
				}
			}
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
	var timed []byte
	if withTimes {
		detail := make([]TimedDriveEntry, len(rows))
		for i, r := range rows {
			detail[i] = TimedDriveEntry{r, modified[r.Name]}
		}
		timed, err = json.Marshal(detail)
		if err != nil || len(timed) > maxTimedCatalog {
			return ErrFile
		}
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
	c.files, c.index, c.timed = files, data, timed
	ok = true
	return nil
}

// StopDrive revokes the dynamic publication and write grant. Ordinary transfers continue.
func (e *Engine) StopDrive() {
	e.StopDriveWrites()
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

// ListDriveWithTimes requests optional file times. Older peers support
// only index. A fallback stays on the same authenticated peer and pin.
func (e *Engine) ListDriveWithTimes(ctx context.Context, peer string) ([]TimedDriveEntry, error) {
	p := drivePeer{peer, e.targetPin(ctx, peer)}
	if peer == "" || !validDigest(p.pin) {
		return nil, ErrUntrusted
	}
	r := RemoteDrive{e: e, id: "catalog"}
	data, err := r.get(ctx, p, "index-times", maxTimedCatalog)
	if err == ErrProtocol && ctx.Err() == nil {
		data, err = r.get(ctx, p, "index", maxCatalog)
	}
	if err != nil {
		return nil, err
	}
	var rows []TimedDriveEntry
	if json.Unmarshal(data, &rows) != nil || len(rows) > 4096 {
		return nil, ErrProtocol
	}
	legacy := make([]DriveEntry, len(rows))
	for i, r := range rows {
		if ms := r.ModifiedMS; ms != nil && (r.Dir || *ms < -62135596800000 || *ms > 253402300799999) {
			return nil, ErrProtocol
		}
		legacy[i] = r.DriveEntry
	}
	if validCatalog(legacy, e.cfg.MaxFileSize) != nil {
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
	if key == "index-times" && c.timed != nil {
		index = c.timed
	}
	p.Unlock()
	if !exists && (id != "catalog" || key != "index" && key != "index-times") {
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
