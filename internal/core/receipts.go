package core

import (
	"context"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	deliveryStatus = "/v5/receipts/"
	receiptTTL     = 24 * time.Hour
	receiptLimit   = 512
)

func operationID(id string) bool {
	if len(id) != 32 || id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// CheckDelivery asks the pinned receiver whether it committed this chunked
// transfer. It never commits a pending upload. A false result without an error
// means no positive receipt was found, not proof that the data never arrived.
// ErrBusy means still pending. Older receivers can return ErrProtocol.
func (e *Engine) CheckDelivery(ctx context.Context, peer, pin, id string) (bool, error) {
	if !operationID(id) {
		return false, ErrProtocol
	}
	if peer == "" || !validDigest(pin) || e.cfg.Pin(peer) != pin {
		return false, ErrUntrusted
	}
	ctx = context.WithValue(ctx, expectedPin{}, pin)
	err := e.exchange(ctx, peer, "GET", deliveryStatus+id, nil, "confirmed")
	if e.cfg.Pin(peer) != pin {
		return false, ErrUntrusted
	}
	if err == ErrExpired {
		return false, nil
	}
	return err == nil, err
}

// Status is a control request like abort. It reveals only an outcome to
// the original authenticated peer and grants no access to the inbox.
func (e *Engine) deliveryState(peer, pin, id string, final *string) string {
	if !operationID(id) || pin == "" || e.cfg.Pin(peer) != pin || e.ctx.Err() != nil {
		return "failed"
	}
	e.mu.Lock()
	o := e.pending[id]
	busy := o != nil && o.peer == peer && o.pin == pin
	r, ok := e.completed[id]
	e.mu.Unlock()
	if busy {
		return "busy"
	}
	if ok && r.peer == peer && r.pin == pin && r.until.After(time.Now()) {
		if r.state == "verifying" {
			return "busy"
		}
		if r.state == "delivered" && (final == nil || *final == r.final) {
			return "confirmed"
		}
		return "expired"
	}
	sum, found, err := e.lookupReceipt(peer, pin, id)
	switch {
	case err == ErrBusy:
		return "busy"
	case err != nil || e.cfg.Pin(peer) != pin || e.ctx.Err() != nil:
		return "failed"
	case found && (final == nil || *final == sum):
		return "confirmed"
	default:
		return "expired"
	}
}

// A directory is dedicated to a single inbox and private to one process.
// LAN and tailnet engines may share it. No engine lock is held for journal
// reads, pruning or fsync.
var receiptFiles dirLocks

func prepareReceipts(c *Config) error {
	if c.ReceiptDir == "" {
		return nil
	}
	if c.ReceiveDir == "" || !filepath.IsAbs(c.ReceiptDir) {
		return ErrFile
	}
	if err := os.MkdirAll(c.ReceiptDir, 0700); err != nil {
		return err
	}
	st, err := os.Lstat(c.ReceiptDir)
	if err != nil || !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0022 != 0 {
		return ErrFile
	}
	dir, err := filepath.EvalSymlinks(c.ReceiptDir)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(c.ReceiveDir, dir); err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return ErrFile
	}
	c.ReceiptDir = dir
	defer receiptFiles.lock(dir)()
	return pruneReceipts(dir, time.Now(), false)
}

func (e *Engine) receiptPath(peer, pin, id string) string {
	// All fields except peer have fixed length. Hash peers before joining
	// to keep the record path opaque and independent of host ID syntax.
	key := digest([]byte(Fingerprint(e.cfg.Certificate) + digest([]byte(e.cfg.ReceiveDir)) + digest([]byte(peer)) + pin + id))
	return filepath.Join(e.cfg.ReceiptDir, key+".receipt")
}

func pruneReceipts(dir string, now time.Time, reserve bool) error {
	// Most reservations need only a count. Avoid sorting or constructing
	// DirEntry objects for every record, and cap work on the fast path.
	if reserve {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		names, err := d.Readdirnames(receiptLimit)
		d.Close()
		if err != nil && err != io.EOF {
			return err
		}
		if len(names) < receiptLimit {
			return nil
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type candidate struct {
		path string
		mod  time.Time
	}
	var files []candidate
	count := 0
	for _, de := range entries {
		name := strings.TrimSuffix(de.Name(), ".pending")
		key, ok := strings.CutSuffix(name, ".receipt")
		if !ok || !validDigest(key) || !de.Type().IsRegular() {
			continue
		}
		count++
		if _, active := writing.Load(dirLockKey(filepath.Join(dir, name))); active {
			continue
		}
		st, err := de.Info()
		if err != nil || !st.Mode().IsRegular() {
			return ErrFile
		}
		path := filepath.Join(dir, de.Name())
		if !st.ModTime().Add(receiptTTL).After(now) {
			if err := os.Remove(path); err != nil {
				return err
			}
			count--
			continue
		}
		files = append(files, candidate{path, st.ModTime()})
	}
	if count < receiptLimit || !reserve && count == receiptLimit {
		return nil
	}
	// Amortize full scans by freeing a page at a time.
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if count <= receiptLimit-32 {
			break
		}
		if err := os.Remove(f.path); err != nil {
			return err
		}
		count--
	}
	if count >= receiptLimit {
		return ErrBusy
	}
	return nil
}

func (e *Engine) lookupReceipt(peer, pin, id string) (string, bool, error) {
	if e.cfg.ReceiptDir == "" {
		return "", false, nil
	}
	defer receiptFiles.lock(e.cfg.ReceiptDir)()
	return e.readReceipt(e.receiptPath(peer, pin, id))
}

// Records contain no original filenames, manifest or credentials. A checksum
// binds the fields to the filename to detect accidental swaps and corruption.
// As with partials, the private directory is trusted, not attacker-writable.
func (e *Engine) readReceipt(path string) (string, bool, error) {
	if _, active := writing.Load(dirLockKey(path)); active {
		return "", false, ErrBusy
	}
	name := path
	st, err := os.Lstat(name)
	if os.IsNotExist(err) {
		name += ".pending"
		st, err = os.Lstat(name)
		if os.IsNotExist(err) {
			return "", false, nil
		}
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 256 {
		return "", false, ErrFile
	}
	f, err := os.Open(name)
	if err != nil {
		return "", false, err
	}
	b, err := io.ReadAll(io.LimitReader(f, 257))
	f.Close()
	if err != nil || len(b) > 256 {
		return "", false, ErrFile
	}
	body, check, ok := strings.Cut(string(b), "\n")
	if !ok || digest([]byte(filepath.Base(path)+body)) != check {
		return "", false, ErrFile
	}
	p := strings.Split(body, ":")
	if len(p) != 3 || !operationID(p[1]) || p[2] != "" && !validDigest(p[2]) {
		return "", false, ErrFile
	}
	sec, err := strconv.ParseInt(p[0], 10, 64)
	age := time.Since(time.Unix(sec, 0))
	// Tolerate a small NTP correction without accepting arbitrary future dates.
	if err != nil || age < -5*time.Minute {
		return "", false, ErrFile
	}
	if age >= receiptTTL {
		return "", false, os.Remove(name)
	}
	if name != path {
		// A crash can split publication and receipt promotion. Only the
		// locally generated, previously absent destination proves rename.
		dst, err := os.Lstat(filepath.Join(e.cfg.ReceiveDir, p[1]+".bin"))
		if os.IsNotExist(err) {
			return "", false, os.Remove(name)
		}
		if err != nil || !dst.Mode().IsRegular() && !dst.IsDir() {
			return "", false, ErrFile
		}
		if err := os.Rename(name, path); err != nil {
			return "", false, err
		}
	}
	return p[2], true, nil
}

// Stage before publishing. Any failure here prevents publication. A successful
// stage owns its slot until release, even if a different engine prunes records.
func (e *Engine) stageReceipt(o *offer, final, dst string) (string, error) {
	if e.cfg.ReceiptDir == "" {
		return "", nil
	}
	path, f, body, err := e.reserveReceipt(o, final, dst)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(f, body+"\n"+digest([]byte(filepath.Base(path)+body)))
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		e.finishReceipt(path, false)
		return "", err
	}
	syncReceiptDir(e.cfg.ReceiptDir)
	return path, nil
}

// Create and mark the pending file atomically with respect to pruning and
// lookups. Its slot stays reserved while the slow writes run outside the lock.
func (e *Engine) reserveReceipt(o *offer, final, dst string) (string, *os.File, string, error) {
	defer receiptFiles.lock(e.cfg.ReceiptDir)()
	path := e.receiptPath(o.peer, o.pin, o.meta.ID)
	if _, exists, err := e.readReceipt(path); err != nil || exists {
		return "", nil, "", ErrBusy
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		return "", nil, "", ErrFile
	}
	now := time.Now()
	if err := pruneReceipts(e.cfg.ReceiptDir, now, true); err != nil {
		return "", nil, "", err
	}
	body := strconv.FormatInt(now.Unix(), 10) + ":" + o.localID + ":" + final
	f, err := os.OpenFile(path+".pending", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", nil, "", err
	}
	if _, busy := writing.LoadOrStore(dirLockKey(path), true); busy {
		f.Close()
		_ = os.Remove(path + ".pending")
		return "", nil, "", ErrBusy
	}
	return path, f, body, nil
}

// Directory sync is best effort on systems which cannot flush a directory.
func syncReceiptDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

func (e *Engine) finishReceipt(path string, published bool) {
	if published {
		syncReceiptDir(e.cfg.ReceiveDir)
	}
	unlock := receiptFiles.lock(e.cfg.ReceiptDir)
	if published {
		_ = os.Rename(path+".pending", path)
	} else {
		_ = os.Remove(path + ".pending")
	}
	unlock()
	if published {
		syncReceiptDir(e.cfg.ReceiptDir)
	}
	writing.Delete(dirLockKey(path))
}
