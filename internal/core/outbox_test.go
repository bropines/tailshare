package core

import (
	"context"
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
	queueMu.Lock()
	s, err := q.read()
	sent.State = "uncertain"
	s.Jobs = append(s.Jobs, sent)
	if err == nil {
		err = q.save(s)
	}
	queueMu.Unlock()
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
