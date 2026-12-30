//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

// Count encrypted bytes at the dialer, even when the dialer receives the
// payload. Break the real socket on the first attempt only.
type syncResumeWire struct {
	net.Conn
	read, write *atomic.Int64
	cut         *atomic.Int64
	after       int64
}

func (c *syncResumeWire) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.read.Add(int64(n)) >= c.after && c.read == c.cut {
		c.Close()
	}
	return n, err
}

func (c *syncResumeWire) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if c.write.Add(int64(n)) >= c.after && c.write == c.cut {
		c.Close()
	}
	return n, err
}

func syncResumeSHA(t *testing.T, path string, size int64) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if n, err := io.Copy(h, f); err != nil || n != size {
		t.Fatal(n, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func syncResumeFixture(t *testing.T, path string, size int64) string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString("begin"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte("end"), size-3); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	return syncResumeSHA(t, path, size)
}

func TestSyncResumeWire(t *testing.T) {
	for _, mode := range []string{"forward", "return", "damaged", "changed", "denied", "cleared", "disabled", "mixed"} {
		t.Run(mode, func(t *testing.T) { checkSyncResume(t, mode, 8<<20+17) })
	}
}

func TestSyncResumeLarge(t *testing.T) {
	v := os.Getenv("TAILSHARE_SYNC_RESUME_MIB")
	if v == "" {
		t.Skip("set TAILSHARE_SYNC_RESUME_MIB=16..1024 for large loopback transfers")
	}
	mib, err := strconv.Atoi(v)
	if err != nil || mib < 16 || mib > 1024 {
		t.Fatal("invalid MiB")
	}
	for _, mode := range []string{"forward", "return"} {
		t.Run(mode, func(t *testing.T) { checkSyncResume(t, mode, int64(mib)<<20) })
	}
}

func checkSyncResume(t *testing.T, mode string, size int64) {
	t.Helper()
	const block = 4 << 20
	const firstSize = 256 << 10
	const planID = "notes"
	src := 0
	if mode == "return" {
		src = 1
	}
	dst := 1 - src
	active := mode != "mixed" && mode != "disabled"
	var approvals [2]atomic.Int32
	var first, second [2]atomic.Int64
	var pair [2]*Service
	var dirs [2]string
	create := func(retry bool) func() {
		old := pair
		var stop func()
		pair, dirs, stop = duplexPair(t, func(i int, c *Config) {
			plan := &c.Sync.Plans[0]
			if retry {
				// Restore both profiles on fresh sockets and keep the original ACL.
				prev := old[i].cfg
				c.Engine.Certificate = prev.Engine.Certificate
				c.Engine.Pin = prev.Engine.Pin
				c.Engine.Authorize = prev.Engine.Authorize
				c.OutboxDir = prev.OutboxDir
				plan.Pin = prev.Sync.Plans[0].Pin
				plan.Directory = prev.Sync.Plans[0].Directory
			}
			plan.Timeout = 30 * time.Minute
			plan.MaxBytes = size
			if src == 1 {
				plan.MaxBytes += firstSize
			}
			plan.TwoWay.Resume = mode != "disabled" && (mode != "mixed" || i == dst)
			plan.TwoWay.Confirm = func(ctx context.Context, r SyncReview) bool {
				approvals[i].Add(1)
				return !(retry && mode == "denied" && i == dst)
			}
			dial := c.Engine.Dial
			c.Engine.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				c, err := dial(ctx, id)
				if err != nil {
					return nil, err
				}
				if retry {
					return &syncResumeWire{Conn: c, read: &second[1-i], write: &second[i]}, nil
				}
				return &syncResumeWire{Conn: c, read: &first[1-i], write: &first[i], cut: &first[src], after: size/2 + (1 << 20)}, nil
			}
		})
		for _, s := range pair {
			deadline := time.Now().Add(5 * time.Second)
			for !s.started.Load() {
				if time.Now().After(deadline) {
					t.Fatal("service failed to start")
				}
				time.Sleep(time.Millisecond)
			}
		}
		return stop
	}
	wait := func(review bool) {
		t.Helper()
		timeout := 20 * time.Second
		if size > 16<<20 {
			timeout = 30 * time.Minute
		}
		start := time.Now()
		for i, s := range pair {
			for {
				j, ok := s.jobs.Get("sync-notes")
				if !ok || time.Since(start) > timeout || j.State == "storage" || !review && j.State == "review" {
					t.Fatal(i, j, ok)
				}
				if j.State == "review" && review || j.State == "idle" && j.Code == "ok" && !review {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	stop := create(false)
	want := syncResumeFixture(t, filepath.Join(dirs[src], "payload"), size)
	var earlier string
	if src == 1 {
		// A sends its whole file before we cut B's return payload.
		earlier = syncResumeFixture(t, filepath.Join(dirs[0], "other"), firstSize)
	}
	if err := pair[0].NotifySync(planID); err != nil {
		t.Fatal(err)
	}
	wait(true)
	if first[src].Load() < size/2 {
		t.Fatal("did not reach planned interruption", first[src].Load())
	}
	dest := filepath.Join(dirs[dst], "payload")
	absent := func() {
		t.Helper()
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Fatal("published partial file", err)
		}
		if src == 1 {
			if _, err := os.Stat(filepath.Join(dirs[1], "other")); !os.IsNotExist(err) {
				t.Fatal("published before round completed", err)
			}
		}
	}
	absent()
	stop()
	create(true)
	for _, s := range pair {
		waitSync(t, s, "review")
	}
	var saved int64
	var savedKey string
	if active {
		parts, err := pair[dst].ListSyncPartials(planID)
		if err != nil || len(parts) != 1 || parts[0].Done < block || parts[0].Done%block != 0 || parts[0].Done >= size || parts[0].Total != size {
			t.Fatal(parts, err)
		}
		saved = parts[0].Done
		savedKey = parts[0].Key
		if src == 1 {
			earlierParts, err := pair[1].ListSyncPartials(planID)
			if err != nil || len(earlierParts) != 1 || earlierParts[0].Done != firstSize {
				t.Fatal(earlierParts, err)
			}
		}
		switch mode {
		case "changed", "denied":
			// Same path, size, timestamp and retained prefix. A new approved SHA
			// must replace the old partial even at the exact quota. If declined,
			// the old partial must remain.
			path := filepath.Join(dirs[src], "payload")
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteAt([]byte("X"), size-1)
			if ce := f.Close(); err != nil || ce != nil {
				t.Fatal(err, ce)
			}
			if err = os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
				t.Fatal(err)
			}
			want = syncResumeSHA(t, path, size)
		case "damaged":
			dir := pair[dst].sync.tasks[0].path + ".partials"
			f, err := os.OpenFile(filepath.Join(dir, "."+parts[0].Key+".pieces"), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteAt([]byte("X"), 0); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
		case "cleared":
			if n, err := pair[dst].ClearSyncPartials(planID); err != nil || n != saved {
				t.Fatal(n, saved, err)
			}
		}
	} else {
		entries, err := os.ReadDir(pair[dst].sync.tasks[0].path + ".partials")
		if len(entries) != 0 || err != nil && !os.IsNotExist(err) {
			t.Fatal(entries, err)
		}
	}
	// B initiates the retry. Both peers have to consent again.
	start := time.Now()
	if err := pair[0].ArmSync(planID); err != nil {
		t.Fatal(err)
	}
	if err := pair[1].RetrySync(planID); err != nil {
		t.Fatal(err)
	}
	wait(mode == "denied")
	elapsed := time.Since(start)
	wire := second[src].Load()
	if approvals[dst].Load() != 2 {
		t.Fatal("missing fresh receiver approval")
	}
	if mode == "denied" {
		absent()
		if parts, err := pair[dst].ListSyncPartials(planID); err != nil || len(parts) != 1 || parts[0].Key != savedKey || parts[0].Done != saved {
			t.Fatal("pruned without consent", parts, err)
		}
		if wire > 1<<20 {
			t.Fatal("payload after denial", wire)
		}
		return
	}
	if approvals[src].Load() != 2 {
		t.Fatal("missing fresh sender approval")
	}
	left := size
	if mode == "forward" || mode == "return" {
		left -= saved
	}
	if wire < left || wire > left+left/100+(1<<20) {
		t.Fatal("wrong retransmitted size", wire, left, saved)
	}
	if src == 1 && second[0].Load() >= firstSize {
		t.Fatal("retransmitted a complete blob", second[0].Load())
	}
	for i, s := range pair {
		if syncResumeSHA(t, filepath.Join(dirs[i], "payload"), size) != want {
			t.Fatal("payload mismatch")
		}
		if src == 1 && syncResumeSHA(t, filepath.Join(dirs[i], "other"), firstSize) != earlier {
			t.Fatal("other mismatch")
		}
		if active {
			if parts, err := s.ListSyncPartials(planID); err != nil || len(parts) != 0 {
				t.Fatal(parts, err)
			}
		}
	}
	t.Logf("size=%d checkpoint=%d retry wire=%d time=%v SHA-256=%s", size, saved, wire, elapsed, want)
}

func TestSyncResumeActiveCleanup(t *testing.T) {
	pending := make(chan struct{})
	release := make(chan struct{})
	pair, dirs, _ := duplexPair(t, func(i int, c *Config) {
		p := c.Sync.Plans[0].TwoWay
		p.Resume = true
		if i == 1 {
			p.Confirm = func(ctx context.Context, _ SyncReview) bool {
				close(pending)
				select {
				case <-release:
					return true
				case <-ctx.Done():
					return false
				}
			}
		}
	})
	writeTreeFixture(t, dirs[0], "hello", "world")
	if _, err := pair[1].ClearSyncPartials("unknown"); !errors.Is(err, ts.ErrRejected) {
		t.Fatal(err)
	}
	if err := pair[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pending:
	case <-time.After(5 * time.Second):
		t.Fatal("missing confirmation")
	}
	if _, err := pair[1].ClearSyncPartials("notes"); !errors.Is(err, ts.ErrBusy) {
		t.Fatal(err)
	}
	if _, err := pair[1].ListSyncPartials("notes"); !errors.Is(err, ts.ErrBusy) {
		t.Fatal(err)
	}
	close(release)
	waitTreeRound(t, pair)
	readTreeFixture(t, dirs[1], "hello", "world")
	if n, err := pair[1].ClearSyncPartials("notes"); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
