package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Outbox owns a dedicated private directory. Use one process per directory.
// No background worker is started. RunNext safely claims at most one due job.
type Outbox struct {
	e     *Engine
	dir   string
	quota int64
	// Protected by the directory lock. Only cache a validated snapshot;
	// every use still reads and fingerprints the actual on-disk bytes.
	index     []byte
	indexHash [sha256.Size]byte
	cached    queueState
}

// Job is a snapshot of a file delivery. An uncertain job needs reconciliation
// or explicit user review, never automatic re-offer.
type Job struct {
	ID, Peer, Pin, Name, SHA256, State, Code, Operation string
	Size                                                int64
	Priority                                            int
	Attempts                                            int
	Due                                                 time.Time
}

// An unversioned index is the legacy subset of format 1. Opening it does
// not mutate it. The next durable update writes the explicit version.
const queueVersion = 1

type queueFormat uint32

// encoding/json may match the same field more than once, including case
// variants. Only absence denotes legacy data. Never downgrade a newer index.
func (v *queueFormat) UnmarshalJSON(b []byte) error {
	var n uint32
	if *v != 0 || json.Unmarshal(b, &n) != nil || n != queueVersion {
		return ErrFile
	}
	*v = queueFormat(n)
	return nil
}

type queueState struct {
	Version    queueFormat `json:",omitempty"`
	Owner      string
	Jobs       []Job
	Admissions []admission `json:",omitempty"`
}

var queueMu dirLocks
var runningJobs sync.Map

func (e *Engine) OpenOutbox(dir string, quota int64) (*Outbox, error) {
	if !filepath.IsAbs(dir) || quota < 1 || filepath.Clean(dir) == filepath.Clean(e.cfg.ReceiveDir) {
		return nil, ErrFile
	}
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return nil, ErrFile
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	for _, private := range []string{e.cfg.ReceiveDir, e.cfg.ReceiptDir} {
		if private != "" {
			if rel, er := filepath.Rel(private, dir); er == nil && (rel == "." || filepath.IsLocal(rel)) {
				return nil, ErrFile
			}
		}
	}
	q := &Outbox{e: e, dir: dir, quota: quota}
	defer queueMu.lock(q.dir)()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	s, err := q.snapshot()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, de := range entries {
		if tmp, ok := strings.CutPrefix(de.Name(), ".tailshare-queue-"); ok && len(tmp) > 0 && strings.Trim(tmp, "0123456789") == "" && de.Type().IsRegular() {
			if err := os.Remove(filepath.Join(dir, de.Name())); err != nil {
				return nil, err
			}
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		s.Owner = Fingerprint(e.cfg.Certificate)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		// A Windows daemon may already own the empty profile lock marker.
		if len(entries) == 1 && entries[0].Name() == ".tailshare-profile.lock" {
			st, statErr := entries[0].Info()
			if statErr == nil && st.Mode().IsRegular() && st.Size() == 0 {
				entries = nil
			}
		}
		if len(entries) > 0 {
			return nil, ErrBusy
		}
		if err = q.save(s); err != nil {
			return nil, err
		}
	}
	keep := map[string]bool{}
	for _, j := range s.Jobs {
		keep[j.ID+".payload"] = true
	}
	// A crash between publishing the snapshot and updating the index (or
	// removing a delivered job and unlinking its payload) can leave an orphan.
	for _, de := range entries {
		name := de.Name()
		if _, active := runningJobs.Load(dirLockKey(filepath.Join(dir, name))); active {
			continue
		}
		if !keep[name] && strings.HasSuffix(name, ".payload") && queueID(strings.TrimSuffix(name, ".payload")) && de.Type().IsRegular() {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return nil, err
			}
		}
	}
	return q, nil
}
func queueID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil && id == strings.ToLower(id)
}
func (q *Outbox) payload(id string) string { return filepath.Join(q.dir, id+".payload") }

// Only normalize in-memory reservation keys. On case-sensitive volumes a
// collision must preserve the existing reservation and leave both files alone.
func (q *Outbox) runningKey(id string) string { return dirLockKey(q.payload(id)) }

// read returns a private copy for mutations. snapshot returns immutable
// slices. Read the snapshot under the directory lock before releasing it.
func (q *Outbox) read() (queueState, error) {
	s, err := q.snapshot()
	if err != nil {
		return queueState{}, err
	}
	s.Jobs = slices.Clone(s.Jobs)
	s.Admissions = slices.Clone(s.Admissions)
	return s, nil
}

func (q *Outbox) snapshot() (queueState, error) {
	var s queueState
	p := filepath.Join(q.dir, "queue.json")
	st, err := os.Lstat(p)
	if err != nil {
		return s, err
	}
	if !st.Mode().IsRegular() || st.Size() > 2<<20 {
		return s, ErrFile
	}
	f, err := os.Open(p)
	if err != nil {
		return s, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return s, err
	}
	if !os.SameFile(st, opened) || st.Size() != opened.Size() {
		return s, ErrFile
	}
	// Read one byte past the stated length to reject growth without allowing
	// an oversized replacement to drive unbounded allocation.
	size := int(st.Size())
	b := q.index
	if cap(b) < size+1 || cap(b) > 4*(size+1) {
		b = make([]byte, size+1)
	}
	b = b[:size+1]
	n, err := io.ReadFull(f, b)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return s, err
	}
	if n != size || err != io.ErrUnexpectedEOF {
		return s, ErrFile
	}
	b = b[:size]
	// Bound idle retention even for hand-edited indexes at the 2 MiB limit.
	if cap(b) <= 512<<10 {
		q.index = b
	} else {
		q.index = nil
	}
	h := sha256.Sum256(b)
	owner := Fingerprint(q.e.cfg.Certificate)
	if q.cached.Owner != "" && h == q.indexHash {
		if q.cached.Owner != owner {
			return s, ErrUntrusted
		}
		return q.cached, nil
	}
	if json.Unmarshal(b, &s) != nil || len(s.Jobs) > 256 || !validAdmissions(s.Admissions, s.Jobs) {
		return s, ErrFile
	}
	if s.Owner != owner {
		return s, ErrUntrusted
	}
	seen := map[string]bool{}
	for _, j := range s.Jobs {
		if !queueID(j.ID) || seen[j.ID] || !validDigest(j.Pin) || !validDigest(j.SHA256) || j.Size < 0 || j.Size > 1<<40 || j.Peer == "" || len(j.Peer) > 256 || j.Attempts < 0 || j.Attempts > 8 {
			return s, ErrFile
		}
		seen[j.ID] = true
		switch j.State {
		case "pending":
			if j.Attempts >= 8 {
				return s, ErrFile
			}
		case "review", "paused":
		case "uncertain":
			if !queueID(j.Operation) {
				return s, ErrFile
			}
		default:
			return s, ErrFile
		}
	}
	if len(b) <= 512<<10 {
		q.cached, q.indexHash = s, h
	} else {
		q.cached = queueState{}
	}
	return s, nil
}
func (q *Outbox) save(s queueState) error {
	s.Version = queueVersion
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(data) > 2<<20 {
		return ErrBusy
	}
	f, err := os.CreateTemp(q.dir, ".tailshare-queue-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if ce := f.Close(); err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(q.dir, "queue.json")); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(q.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Enqueue copies an explicitly selected regular file from offset zero without
// moving its cursor. Higher priority runs first, then earlier due time.
func (q *Outbox) Enqueue(ctx context.Context, peer string, f *os.File, name string, due time.Time, priority int) (Job, error) {
	return q.enqueue(ctx, peer, f, name, due, priority, q.e.targetPin(ctx, peer), nil)
}

func (q *Outbox) enqueue(ctx context.Context, peer string, f *os.File, name string, due time.Time, priority int, pin string, record *admission) (Job, error) {
	var j Job
	if _, err := due.UTC().MarshalJSON(); err != nil {
		return j, ErrFile
	}
	if !validDigest(pin) || peer == "" || len(peer) > 256 || !utf8.ValidString(peer) {
		return j, ErrUntrusted
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !validFile(message{Kind: "file", Name: name, MIME: "application/octet-stream", Total: info.Size(), SHA256: pin}, q.e.cfg.MaxFileSize) {
		return j, ErrFile
	}
	media := mime.TypeByExtension(filepath.Ext(name))
	media = strings.ToLower(strings.TrimSpace(strings.SplitN(media, ";", 2)[0]))
	if media == "" {
		media = "application/octet-stream"
	}
	kind := "file"
	if strings.HasPrefix(media, "image/") {
		kind = "image"
	}
	if !q.e.allowed(AccessRequest{PeerID: peer, Pin: pin, Name: name, Kind: kind, MIME: media, Size: info.Size(), Outgoing: true}) {
		return j, ErrRejected
	}
	id, err := newID()
	if err != nil {
		return j, err
	}
	p := q.payload(id)
	unlock := queueMu.lock(q.dir)
	s, err := q.snapshot()
	if err != nil {
		unlock()
		return j, err
	}
	left := q.quota
	for _, x := range s.Jobs {
		left -= x.Size
	}
	if len(s.Jobs) >= 256 || info.Size() > left {
		unlock()
		return j, ErrBusy
	}
	// Persisted jobs reserve space. Serialize staging per directory, without
	// holding the index lock while copying.
	// EnqueueSelection already reserved this slot before resolving the token.
	if record == nil {
		stage := dirLockKey(filepath.Join(q.dir, ".staging"))
		if _, ok := runningJobs.LoadOrStore(stage, true); ok {
			unlock()
			return j, ErrBusy
		}
		defer runningJobs.Delete(stage)
	}
	key := q.runningKey(id)
	if _, busy := runningJobs.LoadOrStore(key, true); busy {
		unlock()
		return j, ErrBusy
	}
	defer runningJobs.Delete(key)
	unlock()
	out, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return j, err
	}
	h := sha256.New()
	err = q.e.hashReader(ctx, io.NewSectionReader(f, 0, info.Size()), io.MultiWriter(h, out))
	if err == nil {
		if st, se := out.Stat(); se != nil || st.Size() != info.Size() {
			err = ErrFile
		}
	}
	if err == nil {
		err = out.Sync()
	}
	if ce := out.Close(); err == nil {
		err = ce
	}
	if err == nil && !(source{info: info}).unchanged(f) {
		err = ErrFile
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		os.Remove(p)
		return j, err
	}
	defer queueMu.lock(q.dir)()
	s, err = q.read()
	if err != nil {
		os.Remove(p)
		return j, err
	}
	j = Job{ID: id, Peer: peer, Pin: pin, Name: name, Size: info.Size(), SHA256: hex.EncodeToString(h.Sum(nil)), State: "pending", Due: due.UTC(), Priority: priority}
	s.Jobs = append(s.Jobs, j)
	if record != nil {
		record.ID, record.Size = j.ID, j.Size
		s.Admissions = append(s.Admissions, *record)
	}
	if err = q.save(s); err != nil {
		if persisted, re := q.read(); re == nil {
			found := false
			for _, x := range persisted.Jobs {
				if x.ID == j.ID {
					found = true
					break
				}
			}
			if !found {
				os.Remove(p)
			}
		}
	}
	return j, err
}

func earlierJob(x, y Job) bool {
	if x.Priority != y.Priority {
		return x.Priority > y.Priority
	}
	return x.Due.Before(y.Due)
}
func (q *Outbox) Jobs() ([]Job, error) {
	unlock := queueMu.lock(q.dir)
	s, err := q.snapshot()
	unlock()
	if err != nil {
		return nil, err
	}
	jobs := slices.Clone(s.Jobs)
	sort.SliceStable(jobs, func(a, b int) bool { return earlierJob(jobs[a], jobs[b]) })
	return jobs, nil
}

func (q *Outbox) change(id string, active bool, fn func(*Job) (bool, error)) error {
	defer queueMu.lock(q.dir)()
	s, err := q.read()
	if err != nil {
		return err
	}
	for i, j := range s.Jobs {
		if j.ID != id {
			continue
		}
		if _, ok := runningJobs.Load(q.runningKey(id)); ok && !active {
			return ErrBusy
		}
		del, err := fn(&s.Jobs[i])
		if err != nil {
			return err
		}
		if del {
			s.Jobs = append(s.Jobs[:i], s.Jobs[i+1:]...)
			s.retireAdmission(id)
		}
		if err = q.save(s); err != nil {
			return err
		}
		if del {
			err = os.Remove(q.payload(id))
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		}
		return err
	}
	return ErrOffer
}

// Remove drops an idle job and its private copy.
func (q *Outbox) Remove(id string) error {
	return q.change(id, false, func(*Job) (bool, error) { return true, nil })
}

// Retry explicitly authorizes a fresh offer. Check an uncertain delivery first.
func (q *Outbox) Retry(id string, due time.Time) error {
	return q.change(id, false, func(j *Job) (bool, error) {
		j.State = "pending"
		j.Operation = ""
		j.Code = ""
		j.Attempts = 0
		j.Due = due.UTC()
		return false, nil
	})
}

// RunNext returns a zero Job and nil when nothing is due. Only failures
// before an offer can be retried automatically.
func (q *Outbox) RunNext(ctx context.Context) (Job, error) {
	return q.run(ctx, "")
}

// RunJob claims only the specified pending job when due.
func (q *Outbox) RunJob(ctx context.Context, id string) (Job, error) {
	if !queueID(id) {
		return Job{}, ErrOffer
	}
	return q.run(ctx, id)
}

// Claim under the index lock with one validated read and one durable write.
// For equal priority and due time the first entry wins, matching Jobs.
func (q *Outbox) claim(ctx context.Context, id string) (Job, error) {
	defer queueMu.lock(q.dir)()
	s, err := q.snapshot()
	if err != nil {
		return Job{}, err
	}
	if err = ctx.Err(); err != nil {
		return Job{}, err
	}
	now := time.Now()
	best := -1
	for i, j := range s.Jobs {
		if (id != "" && j.ID != id) || j.State != "pending" || j.Due.After(now) || best >= 0 && !earlierJob(j, s.Jobs[best]) {
			continue
		}
		if _, busy := runningJobs.Load(q.runningKey(j.ID)); !busy {
			best = i
		}
	}
	if best < 0 {
		return Job{}, nil
	}
	j := s.Jobs[best]
	op, err := newID()
	if err != nil {
		return Job{}, err
	}
	key := q.runningKey(j.ID)
	if _, busy := runningJobs.LoadOrStore(key, true); busy {
		return Job{}, nil
	}
	j.State = "uncertain"
	j.Operation = op
	j.Attempts++
	s.Jobs = slices.Clone(s.Jobs)
	s.Jobs[best] = j
	if err = q.save(s); err != nil {
		runningJobs.Delete(key)
		return Job{}, err
	}
	return j, nil
}

func (q *Outbox) run(ctx context.Context, id string) (Job, error) {
	if err := ctx.Err(); err != nil {
		return Job{}, err
	}
	if q.e.ctx.Err() != nil {
		return Job{}, ErrClosed
	}
	j, err := q.claim(ctx, id)
	if err != nil || j.ID == "" {
		return Job{}, err
	}
	defer runningJobs.Delete(q.runningKey(j.ID))
	claimed := j
	offered := false
	err = q.attempt(ctx, j, &offered)
	j.Code = ErrorCode(err)
	switch {
	case err == nil:
		j.State = "delivered"
	case errors.Is(err, ErrRejected) || errors.Is(err, ErrUntrusted):
		j.State = "review"
	case !offered:
		j.State = "review"
		var ne net.Error
		if j.Attempts < 8 && !terminalTransferError(err) && (errors.As(err, &ne) || staleSocket(err) || errors.Is(err, ErrBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			j.State = "pending"
			j.Due = time.Now().UTC().Add(time.Minute << (j.Attempts - 1))
		}
	}
	lost := false
	saveErr := q.change(j.ID, true, func(cur *Job) (bool, error) {
		if *cur != claimed {
			lost = true
			return false, ErrBusy
		}
		*cur = j
		return j.State == "delivered", nil
	})
	// A lost claim belongs to another writer. Ask the scheduler to recheck
	// durable state instead of publishing this worker's stale delivery result.
	if lost || saveErr == ErrOffer {
		return Job{}, saveErr
	}
	if saveErr != nil {
		return j, saveErr
	}
	return j, err
}

type queuedSend struct {
	job     Job
	offered *bool
}
type queuedKey struct{}

func (q *Outbox) attempt(ctx context.Context, j Job, offered *bool) error {
	if q.e.cfg.Pin(j.Peer) != j.Pin {
		return ErrUntrusted
	}
	if err := q.e.Probe(ctx, j.Peer); err != nil {
		return err
	}
	p := q.payload(j.ID)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() != j.Size {
		return ErrFile
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	if after, err := f.Stat(); err != nil || !os.SameFile(st, after) {
		return ErrFile
	}
	ctx = context.WithValue(WithTag(ctx, j.ID), queuedKey{}, queuedSend{j, offered})
	return q.e.SendOpenFilePrehashed(ctx, j.Peer, f, j.Name, "")
}

// Reconcile queries a previous uncertain attempt. Absence of a receipt is
// never proof of non-delivery and does not schedule another offer.
func (q *Outbox) Reconcile(ctx context.Context, id string) (bool, error) {
	if !queueID(id) {
		return false, ErrOffer
	}
	if _, ok := runningJobs.LoadOrStore(q.runningKey(id), true); ok {
		return false, ErrBusy
	}
	defer runningJobs.Delete(q.runningKey(id))
	jobs, err := q.Jobs()
	if err != nil {
		return false, err
	}
	for _, j := range jobs {
		if j.ID != id || j.State != "uncertain" {
			continue
		}
		ok, err := q.e.CheckDelivery(ctx, j.Peer, j.Pin, j.Operation)
		if err != nil || !ok {
			return false, err
		}
		return true, q.change(id, true, func(cur *Job) (bool, error) {
			if *cur != j {
				return false, ErrBusy
			}
			return true, nil
		})
	}
	return false, ErrOffer
}

// Pause removes an idle pending job from the schedule without deleting its
// snapshot. An uncertain attempt must first be reviewed.
func (q *Outbox) Pause(id string) error {
	return q.change(id, false, func(j *Job) (bool, error) {
		if j.State != "pending" {
			return false, ErrOffer
		}
		j.State = "paused"
		return false, nil
	})
}
