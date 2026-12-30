package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Keep admission evidence after the payload is gone. Never persist raw IPC
// selection handles or client certificates. The index is scoped to one owner.
const retainedAdmissions = 512

type admission struct {
	Key, Selection, ID string
	Size               int64
}

func validAdmissions(records []admission, jobs []Job) bool {
	if len(records) == 0 {
		return true
	}
	if len(records) > retainedAdmissions+len(jobs) {
		return false
	}
	live := make(map[string]int64, len(jobs))
	for _, j := range jobs {
		live[j.ID] = j.Size
	}
	keys, ids := map[string]bool{}, map[string]bool{}
	retired := 0
	for _, r := range records {
		if !validDigest(r.Key) || !validDigest(r.Selection) || !queueID(r.ID) || keys[r.Key] || ids[r.ID] || r.Size < 0 || r.Size > 1<<40 {
			return false
		}
		if size, ok := live[r.ID]; !ok {
			retired++
		} else if size != r.Size {
			return false
		}
		keys[r.Key], ids[r.ID] = true, true
	}
	return retired <= retainedAdmissions
}

// Retire in completion order so a long-running job never loses its record.
func (s *queueState) retireAdmission(id string) {
	if len(s.Admissions) == 0 {
		return
	}
	live := make(map[string]bool, len(s.Jobs))
	for _, j := range s.Jobs {
		live[j.ID] = true
	}
	retired, oldest := 0, -1
	for i, r := range s.Admissions {
		if r.ID == id {
			copy(s.Admissions[i:], s.Admissions[i+1:])
			s.Admissions[len(s.Admissions)-1] = r
			break
		}
	}
	for i, r := range s.Admissions {
		if !live[r.ID] {
			retired++
			if oldest < 0 {
				oldest = i
			}
		}
	}
	if retired > retainedAdmissions {
		s.Admissions = append(s.Admissions[:oldest], s.Admissions[oldest+1:]...)
	}
}

func selectionDigest(pin, peer, token string) string {
	// pin has fixed width; token is a restricted IPC token with no NUL.
	d := sha256.Sum256([]byte(pin + peer + "\x00" + token))
	return hex.EncodeToString(d[:])
}

// EnqueueSelection admits a file once per authenticated client and operation
// (32 lowercase hex digits). On replay the returned Job contains only ID and
// Size, and replay is true, even for cancelled or delivered jobs. The host
// must bind each single-use token to this client and peer, and never recycle
// it. Retains all active and the last 512 retired records. Open transfers
// ownership of the file to the outbox and is never called on a replay.
func (q *Outbox) EnqueueSelection(ctx context.Context, clientPin, operation, peer, token string, open func(context.Context, string, string) (*os.File, string, error)) (job Job, replay bool, err error) {
	if !validDigest(clientPin) || !queueID(operation) || token == "" || len(token) > 64 || open == nil || peer == "" || len(peer) > 256 {
		return Job{}, false, ErrProtocol
	}
	if strings.IndexByte(token, 0) >= 0 {
		return Job{}, false, ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return Job{}, false, err
	}
	pin := q.e.cfg.Pin(peer)
	if !validDigest(pin) {
		return Job{}, false, ErrUntrusted
	}
	d := sha256.Sum256([]byte(clientPin + operation))
	r := admission{Key: hex.EncodeToString(d[:]), Selection: selectionDigest(pin, peer, token)}
	stage := dirLockKey(filepath.Join(q.dir, ".staging"))
	prev, err := q.reserveAdmission(r, stage)
	if err != nil || prev.ID != "" {
		return prev, prev.ID != "", err
	}
	defer runningJobs.Delete(stage)
	if err := ctx.Err(); err != nil {
		return Job{}, false, err
	}
	f, name, err := open(ctx, peer, token)
	if err != nil {
		return Job{}, false, err
	}
	if f == nil {
		return Job{}, false, ErrFile
	}
	defer f.Close()
	j, err := q.enqueue(ctx, peer, f, name, time.Time{}, 0, pin, &r)
	return j, false, err
}

// Decide replay and reserve the single staging slot under the same lock as
// publication. Never consume a one-shot selection while another copy runs.
func (q *Outbox) reserveAdmission(r admission, stage string) (Job, error) {
	defer queueMu.lock(q.dir)()
	s, err := q.snapshot()
	if err != nil {
		return Job{}, err
	}
	for _, prev := range s.Admissions {
		if prev.Key != r.Key {
			continue
		}
		if prev.Selection != r.Selection {
			return Job{}, ErrRejected
		}
		return Job{ID: prev.ID, Size: prev.Size}, nil
	}
	if len(s.Jobs) >= 256 {
		return Job{}, ErrBusy
	}
	if _, busy := runningJobs.LoadOrStore(stage, true); busy {
		return Job{}, ErrBusy
	}
	return Job{}, nil
}
