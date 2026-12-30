package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func queueFile(t *testing.T, q *Outbox, priority int, due time.Time) Job {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "source")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString("example"); err != nil {
		t.Fatal(err)
	}
	j, err := q.Enqueue(context.Background(), "peer", f, "test.txt", due, priority)
	if err != nil {
		t.Fatal(err)
	}
	return j
}
func openTestQueue(t *testing.T, a node) *Outbox {
	t.Helper()
	q, err := a.OpenOutbox(filepath.Join(t.TempDir(), "out"), 100)
	if err != nil {
		t.Fatal(err)
	}
	return q
}
func TestOutboxRestartAndPriority(t *testing.T) {
	a, b := pair(t, 0, -1)
	q := openTestQueue(t, a)
	later := queueFile(t, q, 100, time.Now().Add(time.Hour))
	low := queueFile(t, q, 1, time.Time{})
	high := queueFile(t, q, 2, time.Time{})
	if _, err := b.OpenOutbox(q.dir, 100); err != ErrUntrusted {
		t.Fatal(err)
	}
	q, err := a.OpenOutbox(q.dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var sent Job
	go func() { j, err := q.RunNext(ctx); sent = j; result <- err }()
	ev := b.next(t, "offer")
	if err = q.Remove(high.ID); err != ErrBusy {
		t.Fatal(err)
	}
	if err = b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != nil || sent.ID != high.ID || sent.State != "delivered" {
		t.Fatal(sent, err)
	}
	if _, err = os.Stat(q.payload(high.ID)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// Simulate process death after the remote commit but before the local index update.
	unlock := queueMu.lock(q.dir)
	s, err := q.read()
	sent.State = "uncertain"
	s.Jobs = append(s.Jobs, sent)
	if err == nil {
		err = q.save(s)
	}
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := q.Reconcile(ctx, sent.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err = q.Remove(low.ID); err != nil {
		t.Fatal(err)
	}
	if j, err := q.RunNext(ctx); err != nil || j.ID != "" {
		t.Fatal(j, err)
	}
	if err = q.Remove(later.ID); err != nil {
		t.Fatal(err)
	}
}
func TestOutboxNoSilentReplay(t *testing.T) {
	a, b := pair(t, 0, -1)
	q := openTestQueue(t, a)
	j := queueFile(t, q, 0, time.Time{})
	if err := os.WriteFile(q.payload(j.ID), []byte("altered"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if r, err := q.RunNext(ctx); !errors.Is(err, ErrFile) || r.State != "review" {
		t.Fatal(r, err)
	}
	if len(b.events) != 0 {
		t.Fatal("corrupt source offered")
	}
	if err := q.Retry(j.ID, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(q.payload(j.ID), []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { _, err := q.RunNext(ctx); done <- err }()
	b.next(t, "offer")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if jobs, err := q.Jobs(); err != nil || len(jobs) != 1 || jobs[0].State != "uncertain" {
		t.Fatal(jobs, err)
	}
	if r, err := q.RunNext(context.Background()); err != nil || r.ID != "" {
		t.Fatal(r, err)
	}
}
func TestOutboxOffline(t *testing.T) {
	a, _ := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 0 {
			c.Dial = func(context.Context, string) (net.Conn, error) {
				return nil, &net.OpError{Op: "dial", Err: net.ErrClosed}
			}
		}
	})
	q := openTestQueue(t, a)
	queueFile(t, q, 0, time.Time{})
	j, err := q.RunNext(context.Background())
	if err == nil || j.State != "pending" || !j.Due.After(time.Now()) {
		t.Fatal(j, err)
	}
}

func TestOutboxRejectsMissingIndexAndCancelledWorker(t *testing.T) {
	a, _ := pair(t, 0, -1)
	q := openTestQueue(t, a)
	j := queueFile(t, q, 0, time.Time{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := q.RunNext(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	if jobs, err := q.Jobs(); err != nil || len(jobs) != 1 || jobs[0] != j {
		t.Fatal(jobs, err)
	}
	if err := os.Remove(filepath.Join(q.dir, "queue.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Jobs(); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := a.OpenOutbox(q.dir, 100); err != ErrBusy {
		t.Fatal(err)
	}
	if _, err := os.Stat(q.payload(j.ID)); err != nil {
		t.Fatal(err)
	}
}

func TestOutboxPolicyAndQuota(t *testing.T) {
	a, _ := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) { c.Authorize = func(x AccessRequest) bool { return x.Kind == "image" } })
	q := openTestQueue(t, a)
	f := driveFixture(t, []byte("hello"))
	ctx := context.Background()
	if _, err := q.Enqueue(ctx, "peer", f, "x.txt", time.Time{}, 0); err != ErrRejected {
		t.Fatal(err)
	}
	q.quota = 4
	if _, err := q.Enqueue(ctx, "peer", f, "x.png", time.Time{}, 0); err != ErrBusy {
		t.Fatal(err)
	}
}

func TestOutboxRechecksSameSizeAndTime(t *testing.T) {
	a, _ := pair(t, 0, -1)
	q := openTestQueue(t, a)
	j := queueFile(t, q, 1, time.Time{})
	jobs, err := q.Jobs()
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	jobs[0].Name = "invalid"
	if jobs, err = q.Jobs(); err != nil || len(jobs) != 1 || jobs[0] != j {
		t.Fatal(jobs, err)
	}
	p := filepath.Join(q.dir, "queue.json")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	replace := func(before, after string) {
		t.Helper()
		updated := bytes.Replace(data, []byte(before), []byte(after), 1)
		if len(updated) != len(data) || bytes.Equal(data, updated) {
			t.Fatal("invalid fixture")
		}
		if err := os.WriteFile(p, updated, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, st.ModTime(), st.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	replace("pending", "damaged")
	if _, err := q.Jobs(); err != ErrFile {
		t.Fatal(err)
	}
	replace(Fingerprint(a.cfg.Certificate), j.Pin)
	if _, err := q.Jobs(); err != ErrUntrusted {
		t.Fatal(err)
	}
	replace("test.txt", "next.txt")
	if jobs, err = q.Jobs(); err != nil || len(jobs) != 1 || jobs[0].Name != "next.txt" {
		t.Fatal(jobs, err)
	}
}

func TestOutboxIndependentIndexLocks(t *testing.T) {
	a, _ := pair(t, 0, -1)
	q, other := openTestQueue(t, a), openTestQueue(t, a)
	unlock := queueMu.lock(q.dir)
	defer unlock()
	done := make(chan error, 1)
	go func() { _, err := other.Jobs(); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("independent directory blocked")
	}
}

func TestOutboxClaimAcrossHandles(t *testing.T) {
	a, _ := pair(t, 0, -1)
	q := openTestQueue(t, a)
	first := queueFile(t, q, 1, time.Time{})
	second := queueFile(t, q, 1, time.Time{})
	other, err := a.OpenOutbox(q.dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan Job, 2)
	for _, h := range []*Outbox{q, other} {
		go func() {
			j, err := h.claim(context.Background(), first.ID)
			if err != nil {
				t.Error(err)
			}
			results <- j
		}()
	}
	defer runningJobs.Delete(q.runningKey(first.ID))
	x, y := <-results, <-results
	if x.ID == "" {
		x, y = y, x
	}
	if x.ID != first.ID || x.State != "uncertain" || x.Attempts != 1 || y.ID != "" {
		t.Fatal(x, y)
	}
	jobs, err := q.Jobs()
	if err != nil || len(jobs) != 2 || jobs[0] != x || jobs[1] != second {
		t.Fatal(jobs, err)
	}
}

func TestOutboxDoesNotOverwriteExternalChange(t *testing.T) {
	for _, mode := range []string{"changed", "removed"} {
		t.Run(mode, func(t *testing.T) {
			a, b := pair(t, 0, -1)
			q := openTestQueue(t, a)
			j := queueFile(t, q, 1, time.Time{})
			type result struct {
				job Job
				err error
			}
			done := make(chan result, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			go func() { sent, err := q.RunJob(ctx, j.ID); done <- result{sent, err} }()
			ev := b.next(t, "offer")
			p := filepath.Join(q.dir, "queue.json")
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			changed := bytes.Replace(data, []byte("test.txt"), []byte("next.txt"), 1)
			want := ErrBusy
			if mode == "removed" {
				want = ErrOffer
				changed, err = json.Marshal(queueState{Owner: Fingerprint(a.cfg.Certificate)})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(p, changed, 0600); err != nil {
				t.Fatal(err)
			}
			if err := b.Accept(ev.ID); err != nil {
				t.Fatal(err)
			}
			if got := <-done; got.err != want || got.job != (Job{}) {
				t.Fatal(got)
			}
			if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, changed) {
				t.Fatal(err)
			}
			if _, err := os.Stat(q.payload(j.ID)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOutboxReopenKeepsStagingPayload(t *testing.T) {
	a, _ := pair(t, 0, -1)
	q, err := a.OpenOutbox(filepath.Join(t.TempDir(), "MiXeD"), 100)
	if err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef0123456789abcdef"
	key := q.runningKey(id)
	if _, busy := runningJobs.LoadOrStore(key, true); busy {
		t.Fatal("unexpected active job")
	}
	defer runningJobs.Delete(key)
	p := q.payload(id)
	if err := os.WriteFile(p, []byte("staging"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Dir(q.dir), "mixed")
	aInfo, err := os.Stat(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	if bInfo, err := os.Stat(dir); err != nil || !os.SameFile(aInfo, bInfo) {
		dir = q.dir
	}
	if _, err := a.OpenOutbox(dir, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}

func TestOutboxMigration(t *testing.T) {
	a, _ := pair(t, 0, -1)
	q := openTestQueue(t, a)
	path := filepath.Join(q.dir, "queue.json")
	legacy := []byte(`{"Owner":"` + Fingerprint(a.cfg.Certificate) + `","Jobs":[]}`)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.OpenOutbox(q.dir, 100); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, legacy) {
		t.Fatal("read mutated legacy queue")
	}
	queueFile(t, q, 1, time.Now().Add(time.Hour))
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(b, []byte(`"Version":1`)) {
		t.Fatal(err)
	}
	for _, field := range []string{`"Version":null`, `"Version":0`, `"Version":1,"version":1`, `"Version":2,"version":1`} {
		bad := bytes.Replace(b, []byte(`"Version":1`), []byte(field), 1)
		if err := os.WriteFile(path, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := q.Jobs(); !errors.Is(err, ErrFile) {
			t.Fatal(field, err)
		}
	}
	future := bytes.Replace(b, []byte(`"Version":1`), []byte(`"Version":2`), 1)
	if err := os.WriteFile(path, future, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Jobs(); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if _, err := a.OpenOutbox(q.dir, 100); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, future) {
		t.Fatal("overwrote future index")
	}
}
