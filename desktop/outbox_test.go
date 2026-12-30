package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

func testOutbox(t *testing.T) (*outbox, string, *pinStore) {
	t.Helper()
	n, _ := testNetwork(t)
	dir := t.TempDir()
	q, err := openOutbox(dir, n.profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.lock.Close() })
	pins, err := openPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"phone", "tablet"} {
		if err := pins.update(id, strings.Repeat(string("ab"[i]), 64)); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "example.txt")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	return q, path, pins
}

func TestOutboxGroupAndIdentity(t *testing.T) {
	q, path, pins := testOutbox(t)
	ctx := t.Context()
	if _, err := openOutbox(q.dir, q.Profile); !errors.Is(err, tailshare.ErrBusy) {
		t.Fatal(err)
	}
	if err := q.edit(ctx, []string{"group", "friends", "phone", "unknown"}); !errors.Is(err, tailshare.ErrUntrusted) {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"group", "friends", "phone", "tablet"}, {"add", "--at", "2099-01-01T00:00:00Z", "@friends", path}, {"group", "friends", "tablet"}} {
		if err := q.edit(ctx, args); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.save(); err != nil {
		t.Fatal(err)
	}
	q.lock.Close()
	if _, err := openOutbox(q.dir, "different"); err == nil {
		t.Fatal("profile mismatch")
	}
	q, err := openOutbox(q.dir, q.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer q.lock.Close()
	if len(q.Items) != 2 || q.Items[0].Recipient.ID != "phone" || len(q.Groups["friends"]) != 1 {
		t.Fatal(q)
	}
	if err := q.process(ctx, func(context.Context, outboxItem) error { t.Fatal("premature send"); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := pins.update("phone", ""); err != nil {
		t.Fatal(err)
	}
	if err := pins.update("phone", strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	n, _ := testNetwork(t)
	if err := q.deliver(ctx, n, q.Items[0]); !errors.Is(err, tailshare.ErrUntrusted) {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(q.dir, "identity.pem")); err != nil {
		t.Fatal(err)
	}
	if err := q.deliver(ctx, n, q.Items[1]); !errors.Is(err, tailshare.ErrUntrusted) {
		t.Fatal(err)
	}
}

func TestOutboxSnapshot(t *testing.T) {
	q, path, _ := testOutbox(t)
	ctx := t.Context()
	if err := q.edit(ctx, []string{"add", "phone", path}); err != nil {
		t.Fatal(err)
	}
	j := q.Items[0]
	if err := q.withSnapshot(ctx, j, func(f *os.File) error {
		if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
			return err
		}
		b, err := io.ReadAll(f)
		if string(b) != "first" {
			t.Fatalf("sent %q", b)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.withSnapshot(ctx, j, func(*os.File) error { t.Fatal("sent changed file"); return nil }); !errors.Is(err, tailshare.ErrFile) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(q.dir, ".outbox-snapshot")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestOutboxRetryAndRejection(t *testing.T) {
	q, path, _ := testOutbox(t)
	ctx := t.Context()
	if err := q.edit(ctx, []string{"add", "phone", path}); err != nil {
		t.Fatal(err)
	}
	n, _ := testNetwork(t)
	if err := q.process(ctx, func(c context.Context, j outboxItem) error { return q.deliver(c, n, j) }); err != nil {
		t.Fatal(err)
	}
	j := q.Items[0]
	if j.Attempts != 1 || j.State != "pending" || !j.Due.After(time.Now()) {
		t.Fatal(j)
	}
	if err := q.edit(ctx, []string{"retry", j.ID}); err != nil {
		t.Fatal(err)
	}
	if err := q.process(ctx, func(context.Context, outboxItem) error { return tailshare.ErrRejected }); err != nil {
		t.Fatal(err)
	}
	if q.Items[0].State != "rejected" {
		t.Fatal(q.Items)
	}
	if err := q.process(ctx, func(context.Context, outboxItem) error { t.Fatal("retried rejection"); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := q.edit(ctx, []string{"retry", j.ID}); err != nil {
		t.Fatal(err)
	}
	if err := q.process(ctx, func(context.Context, outboxItem) error { return nil }); err != nil || len(q.Items) != 0 {
		t.Fatal(q.Items, err)
	}
}

func TestOutboxInterruptedWorker(t *testing.T) {
	q, path, _ := testOutbox(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := q.edit(ctx, []string{"add", "phone", path}); err != nil {
		t.Fatal(err)
	}
	err := q.process(ctx, func(context.Context, outboxItem) error { cancel(); return ctx.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	q.lock.Close()
	reopened, err := openOutbox(q.dir, q.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.lock.Close()
	if reopened.Items[0].State != "uncertain" {
		t.Fatal(reopened.Items)
	}
	if err := reopened.process(t.Context(), func(context.Context, outboxItem) error { t.Fatal("retried uncertain delivery"); return nil }); err != nil {
		t.Fatal(err)
	}
}
