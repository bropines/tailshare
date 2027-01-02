//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func duplexPair(t *testing.T, modify func(int, *Config)) ([2]*Service, [2]string, func()) {
	t.Helper()
	var services [2]*Service
	var dirs [2]string
	var listeners [2]net.Listener
	configs := [2]Config{syncFixture(t).cfg, syncFixture(t).cfg}
	for i := range 2 {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners[i] = l
		t.Cleanup(func() { l.Close() })
	}
	var closeFns []func()
	for i, c := range configs {
		other := listeners[1-i].Addr().String()
		pin := ts.Fingerprint(configs[1-i].Engine.Certificate)
		c.Engine.Pin = func(string) string { return pin }
		c.Engine.Dial = func(ctx context.Context, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp4", other)
		}
		c.Engine.Authorize = func(r ts.AccessRequest) bool {
			return r.Pin == pin && (r.Kind == "sync" && r.Name == "notes" || r.Kind == "file")
		}
		p := &c.Sync.Plans[0]
		p.Pin = pin
		p.Timeout = 10 * time.Second
		p.TwoWay = &TwoWaySync{Delete: true, Confirm: func(context.Context, SyncReview) bool { return true }}
		if modify != nil {
			modify(i, &c)
		}
		dirs[i] = p.Directory
		configs[i] = c
	}
	for i, c := range configs {
		s, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		services[i] = s
		go s.Engine().Serve(listeners[i])
		closeFns = append(closeFns, startSyncTest(t, s))
	}
	return services, dirs, func() {
		for _, f := range closeFns {
			f()
		}
	}
}

func writeTreeFixture(t *testing.T, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func readTreeFixture(t *testing.T, dir, name, expected string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(data) != expected {
		t.Fatalf("%s: size=%d err=%v", name, len(data), err)
	}
}
func waitTreeRound(t *testing.T, pair [2]*Service) {
	t.Helper()
	for _, s := range pair {
		if j := waitSync(t, s, "idle"); j.Code != "ok" {
			t.Fatal(j)
		}
	}
}
func TestSyncTwoWay(t *testing.T) {
	var decisions atomic.Int32
	p, dirs, stop := duplexPair(t, func(i int, c *Config) {
		c.Sync.Plans[0].TwoWay.Confirm = func(ctx context.Context, r SyncReview) bool {
			decisions.Add(1)
			return r.ID == "notes" && r.Peer == "other" && r.Pin == c.Sync.Plans[0].Pin
		}
	})
	writeTreeFixture(t, dirs[0], "articles/document", "draft")
	writeTreeFixture(t, dirs[0], "blank", "")
	writeTreeFixture(t, dirs[1], "other", "new")
	syncRound := func(i int) {
		if err := p[i].NotifySync("notes"); err != nil {
			t.Fatal(err)
		}
		waitTreeRound(t, p)
	}
	syncRound(0)
	readTreeFixture(t, dirs[0], "other", "new")
	readTreeFixture(t, dirs[1], "articles/document", "draft")
	readTreeFixture(t, dirs[1], "blank", "")
	// Restore the same durable plan journal and verify one-sided edits.
	stop()
	p, _, _ = duplexPair(t, func(i int, c *Config) {
		c.Engine.Certificate = p[i].cfg.Engine.Certificate
		c.Engine.Pin = p[i].cfg.Engine.Pin
		c.Engine.Authorize = p[i].cfg.Engine.Authorize
		c.Sync.Plans[0].Pin = p[i].cfg.Sync.Plans[0].Pin
		c.OutboxDir = p[i].cfg.OutboxDir
		c.Sync.Plans[0].Directory = dirs[i]
	})
	writeTreeFixture(t, dirs[1], "articles/document", "final")
	writeTreeFixture(t, dirs[0], "other", "A")
	writeTreeFixture(t, dirs[1], "other", "B")
	if err := os.Remove(filepath.Join(dirs[0], "blank")); err != nil {
		t.Fatal(err)
	}
	syncRound(1)
	for _, dir := range dirs {
		readTreeFixture(t, dir, "articles/document", "final")
		if _, err := os.Stat(filepath.Join(dir, "blank")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
		a, b := "A", "B"
		if syncDigest(a) > syncDigest(b) {
			a, b = b, a
		}
		readTreeFixture(t, dir, "other", a)
		readTreeFixture(t, dir, "other.conflict-"+syncDigest(b)[:12], b)
	}
	if decisions.Load() != 2 {
		t.Fatal("missing confirmation")
	}
	syncRound(0)
}

func TestSyncTwoWayCrossed(t *testing.T) {
	var ready atomic.Int32
	barrier := make(chan struct{})
	p, dirs, _ := duplexPair(t, func(_ int, c *Config) {
		dial := c.Engine.Dial
		c.Engine.Dial = func(ctx context.Context, id string) (net.Conn, error) {
			if ready.Add(1) == 2 {
				close(barrier)
			}
			select {
			case <-barrier:
				return dial(ctx, id)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	})
	data := strings.Repeat("xyz", 70000)
	writeTreeFixture(t, dirs[0], "one", data)
	writeTreeFixture(t, dirs[1], "two", data+"x")
	for _, s := range p {
		if err := s.NotifySync("notes"); err != nil {
			t.Fatal(err)
		}
	}
	waitTreeRound(t, p)
	readTreeFixture(t, dirs[0], "two", data+"x")
	readTreeFixture(t, dirs[1], "one", data)
	if ready.Load() != 2 {
		t.Fatal("expected 2 concurrent dials")
	}
}

func TestSyncTwoWayFailClosed(t *testing.T) {
	for _, mode := range []string{"consent", "sync-acl", "file-acl", "revoked", "paused", "different", "quota", "changed"} {
		t.Run(mode, func(t *testing.T) {
			var denied atomic.Bool
			p, dirs, _ := duplexPair(t, func(i int, c *Config) {
				if i != 1 {
					return
				}
				plan := &c.Sync.Plans[0]
				auth := c.Engine.Authorize
				switch mode {
				case "different":
					plan.ID = "other"
				case "quota":
					plan.MaxBytes = 1
				}
				c.Engine.Authorize = func(r ts.AccessRequest) bool {
					return !denied.Load() && !(mode == "sync-acl" && r.Kind == "sync") && !(mode == "file-acl" && r.Kind == "file" && !r.Outgoing) && auth(r)
				}
				plan.TwoWay.Confirm = func(context.Context, SyncReview) bool {
					if mode == "revoked" {
						denied.Store(true)
					}
					if mode == "changed" {
						writeTreeFixture(t, plan.Directory, "local", "changed")
					}
					return mode != "consent"
				}
			})
			writeTreeFixture(t, dirs[0], "source", "content")
			writeTreeFixture(t, dirs[1], "local", "x")
			if mode == "paused" {
				if err := p[1].PauseSync("notes"); err != nil {
					t.Fatal(err)
				}
			}
			if err := p[0].NotifySync("notes"); err != nil {
				t.Fatal(err)
			}
			waitSync(t, p[0], "review")
			if _, err := os.Stat(filepath.Join(dirs[0], "local")); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dirs[1], "source")); !os.IsNotExist(err) {
				t.Fatal(err)
			}
		})
	}
}

func TestSyncTwoWayReviewRetry(t *testing.T) {
	var approve atomic.Bool
	p, dirs, _ := duplexPair(t, func(i int, c *Config) {
		if i == 1 {
			c.Sync.Plans[0].TwoWay.Confirm = func(ctx context.Context, r SyncReview) bool {
				if r.After["x"].SHA256 != syncDigest("version") {
					return false
				}
				// A UI's copy must not affect the private plan.
				delete(r.After, "x")
				return approve.Load()
			}
		}
	})
	writeTreeFixture(t, dirs[0], "x", "version")
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	for _, s := range p {
		waitSync(t, s, "review")
	}
	approve.Store(true)
	if err := p[1].ArmSync("notes"); err != nil {
		t.Fatal(err)
	}
	waitSync(t, p[1], "idle")
	if err := p[0].RetrySync("notes"); err != nil {
		t.Fatal(err)
	}
	waitTreeRound(t, p)
	readTreeFixture(t, dirs[1], "x", "version")
}

func TestSyncTwoWayCancelled(t *testing.T) {
	waiting := make(chan struct{})
	p, dirs, _ := duplexPair(t, func(i int, c *Config) {
		if i == 1 {
			c.Sync.Plans[0].TwoWay.Confirm = func(ctx context.Context, _ SyncReview) bool {
				close(waiting)
				<-ctx.Done()
				return true
			}
		}
	})
	writeTreeFixture(t, dirs[0], "x", "version")
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("no approval prompt")
	}
	if err := p[1].PauseSync("notes"); err != nil {
		t.Fatal(err)
	}
	waitSync(t, p[1], "paused")
	waitSync(t, p[0], "review")
	if _, err := os.Stat(filepath.Join(dirs[1], "x")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestSyncTwoWayConflictBoundaries(t *testing.T) {
	base := treeIndex(syncTree{"x": treeEntry("origin")})
	a := treeManifest{Base: treeDigest(base), Limit: 100, Delete: true, Files: syncTree{"x": treeEntry("origin")}}
	b := treeManifest{Base: a.Base, Limit: 100, Delete: false, Files: syncTree{}}
	check := func(expected int) {
		t.Helper()
		got, _, err := reconcileTrees(a, b, base)
		if err != nil || len(got) != expected {
			t.Fatal(got, err)
		}
	}
	check(1)
	b.Delete = true
	check(0)
	b.Base = syncDigest("different")
	check(1)
	b.Files["x"] = treeEntry("edited")
	check(2)
	a.Files["x"] = treeEntry("newer")
	b.Base = a.Base
	check(2)
	if boundedManifest([]byte(`{"Files":{` + strings.Repeat(`"k":{},`, 4096) + `}}`)) {
		t.Fatal("unbounded keys")
	}
	if boundedManifest([]byte(`{"Files":{"k":[1]}}`)) {
		t.Fatal("array accepted")
	}
	if !boundedManifest([]byte(`{"Files":{"key{}}}":{}}}`)) {
		t.Fatal("braces in name")
	}
}

func TestSyncTwoWayProfileGuards(t *testing.T) {
	for _, mode := range []string{"acl", "consent", "callback", "alias", "retries"} {
		t.Run(mode, func(t *testing.T) {
			f := syncFixture(t)
			f.cfg.Engine.Authorize = func(ts.AccessRequest) bool { return true }
			p := &f.cfg.Sync.Plans[0]
			p.TwoWay = &TwoWaySync{Confirm: func(context.Context, SyncReview) bool { return true }}
			switch mode {
			case "acl":
				f.cfg.Engine.Authorize = nil
			case "consent":
				p.TwoWay.Confirm = nil
			case "retries":
				p.TwoWay.BusyRetries = 8
			case "callback":
				p.Exchange = func(context.Context, *ts.Engine, SyncPlan) error { return nil }
			case "alias":
				path := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(filepath.Dir(p.Directory), path); err != nil {
					t.Skip(err)
				}
				q := *p
				q.ID = "second"
				q.Directory = filepath.Join(path, filepath.Base(p.Directory))
				f.cfg.Sync.Plans = append(f.cfg.Sync.Plans, q)
			}
			if s, err := New(f.cfg); err == nil {
				s.Close()
				t.Fatal("unsafe config")
			}
		})
	}
}

func TestSyncTwoWayLarge(t *testing.T) {
	raw := os.Getenv("TAILSHARE_SYNC_MIB")
	if raw == "" {
		t.Skip("set TAILSHARE_SYNC_MIB=1..1024 for two files")
	}
	mib, err := strconv.Atoi(raw)
	if err != nil || mib < 1 || mib > 1024 {
		t.Fatal("invalid MiB")
	}
	size := int64(mib) << 20
	p, dirs, _ := duplexPair(t, func(_ int, c *Config) {
		plan := &c.Sync.Plans[0]
		plan.MaxBytes = 2 * size
		plan.Timeout = 30 * time.Minute
		plan.TwoWay.Confirm = func(ctx context.Context, r SyncReview) bool {
			return len(r.Send) == 1 && len(r.Receive) == 1 && r.SendBytes == size && r.ReceiveBytes == size
		}
	})
	names := [2]string{"a.bin", "b.bin"}
	var hashes [2]string
	hash := func(dir, name string) string {
		f, err := os.Open(filepath.Join(dir, name))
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
	for i, dir := range dirs {
		f, err := os.Create(filepath.Join(dir, names[i]))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(names[i]); err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteAt([]byte("end"), size-3); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		hashes[i] = hash(dir, names[i])
	}
	start := time.Now()
	if err = p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	for _, s := range p {
		for {
			j, ok := s.jobs.Get("sync-notes")
			if !ok || j.State == "review" || j.State == "storage" || time.Since(start) > 30*time.Minute {
				t.Fatal(j, ok)
			}
			if j.State == "idle" && j.Code == "ok" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	elapsed := time.Since(start)
	for _, dir := range dirs {
		for i, name := range names {
			if hash(dir, name) != hashes[i] {
				t.Fatal(name, "bad final SHA")
			}
		}
	}
	t.Logf("bidirectional loopback 2 × %d MiB, %s including scans and confirmation, SHA256 %v", mib, elapsed, hashes)
}

func TestSyncTwoWayAggregateRevocation(t *testing.T) {
	var revoked atomic.Bool
	p, dirs, _ := duplexPair(t, func(i int, c *Config) {
		if i == 1 {
			auth := c.Engine.Authorize
			c.Engine.Authorize = func(r ts.AccessRequest) bool { return auth(r) && !(revoked.Load() && r.Kind == "sync" && r.Size > 4) }
			c.Sync.Plans[0].TwoWay.Confirm = func(context.Context, SyncReview) bool { revoked.Store(true); return true }
		}
	})
	writeTreeFixture(t, dirs[0], "one", "1234")
	writeTreeFixture(t, dirs[0], "two", "4321")
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	for _, s := range p {
		waitSync(t, s, "review")
	}
	if !revoked.Load() {
		t.Fatal("approval not reached")
	}
	if files, err := os.ReadDir(dirs[1]); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestSyncTwoWayReceiverClose(t *testing.T) {
	waiting := make(chan struct{})
	p, dirs, _ := duplexPair(t, func(i int, c *Config) {
		if i == 1 {
			c.Sync.Plans[0].TwoWay.Confirm = func(ctx context.Context, _ SyncReview) bool {
				close(waiting)
				<-ctx.Done()
				return true
			}
		}
	})
	writeTreeFixture(t, dirs[0], "x", "version")
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("no approval prompt")
	}
	closed := make(chan struct{})
	go func() { p[1].Engine().Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("receiver shutdown blocked")
	}
	waitSync(t, p[0], "review")
	if _, err := os.Stat(filepath.Join(dirs[1], "x")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestSyncTwoWayBackupOrphan(t *testing.T) {
	configure := func(_ int, c *Config) { c.Sync.Plans[0].MaxBytes = 1024 }
	p, dirs, stop := duplexPair(t, configure)
	old, next := strings.Repeat("a", 600), strings.Repeat("b", 600)
	writeTreeFixture(t, dirs[0], "big.bin", old)
	round := func() {
		if err := p[0].NotifySync("notes"); err != nil {
			t.Fatal(err)
		}
		waitTreeRound(t, p)
	}
	round()
	stop()
	versions := p[1].sync.tasks[0].path + ".versions"
	orphan := treePut(t, versions, ".pending-CRASHEDORPHAN123456", old)
	p, _, _ = duplexPair(t, func(i int, c *Config) {
		configure(i, c)
		c.Engine.Certificate = p[i].cfg.Engine.Certificate
		c.Engine.Pin = p[i].cfg.Engine.Pin
		c.Engine.Authorize = p[i].cfg.Engine.Authorize
		c.Sync.Plans[0].Pin = p[i].cfg.Sync.Plans[0].Pin
		c.OutboxDir = p[i].cfg.OutboxDir
		c.Sync.Plans[0].Directory = dirs[i]
	})
	writeTreeFixture(t, dirs[0], "big.bin", next)
	round()
	readTreeFixture(t, dirs[1], "big.bin", next)
	treeCheck(t, filepath.Join(versions, backupName("big.bin", treeEntry(old))), old)
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan still present: %v", err)
	}
}

func TestSyncTwoWayConflictSymmetry(t *testing.T) {
	f := func(digit string) syncFile { return syncFile{SHA: strings.Repeat(digit, 64), Bytes: 1} }
	dst := "x.conflict-" + f("2").SHA[:12]
	a := treeManifest{Base: treeDigest(nil), Limit: 100, Files: syncTree{"x": f("1"), dst: f("3")}}
	b := treeManifest{Base: a.Base, Limit: 100, Files: syncTree{"x": f("2"), dst: f("2")}}
	for range 2 {
		if _, _, err := reconcileTrees(a, b, nil); err != ts.ErrFile {
			t.Errorf("collision accepted: %v", err)
		}
		a, b = b, a
	}
}

func TestSyncTwoWayCrossPlanBusy(t *testing.T) {
	var ready atomic.Int32
	barrier := make(chan struct{})
	var second [2]string
	p, dirs, _ := duplexPair(t, func(i int, c *Config) {
		other := c.Sync.Plans[0]
		second[i] = t.TempDir()
		other.ID, other.Directory = "more", second[i]
		c.Sync.Plans = append(c.Sync.Plans, other)
		c.Engine.Authorize = func(r ts.AccessRequest) bool { return r.Kind == "sync" || r.Kind == "file" }
		dial := c.Engine.Dial
		c.Engine.Dial = func(ctx context.Context, id string) (net.Conn, error) {
			if ready.Add(1) == 2 {
				close(barrier)
			}
			select {
			case <-barrier:
				return dial(ctx, id)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	})
	writeTreeFixture(t, dirs[0], "x", "one")
	writeTreeFixture(t, second[1], "y", "two")
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	if err := p[1].NotifySync("more"); err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(8 * time.Second)
	for _, s := range p {
		for _, id := range []string{"notes", "more"} {
			for {
				j, _ := s.jobs.Get("sync-" + id)
				if j.State == "idle" && j.Code == "ok" {
					break
				}
				if j.State == "review" || time.Now().After(end) {
					t.Fatal(id, j)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	readTreeFixture(t, dirs[1], "x", "one")
	readTreeFixture(t, second[0], "y", "two")
}

func TestSyncTwoWayHistoryRecovery(t *testing.T) {
	for _, mode := range []string{"bytes", "entries"} {
		t.Run(mode, func(t *testing.T) {
			p, dirs, _ := duplexPair(t, func(_ int, c *Config) {
				plan := &c.Sync.Plans[0]
				plan.MaxBytes = 4
				plan.TwoWay.HistoryBytes = 8
				if mode == "entries" {
					plan.TwoWay.HistoryEntries = 2
					plan.TwoWay.HistoryBytes = 32
				}
			})
			s := p[1]
			for _, v := range []string{"aaa", "bbb", "ccc", "ddd"} {
				writeTreeFixture(t, dirs[0], "f", v)
				if err := p[0].NotifySync("notes"); err != nil {
					t.Fatal(err)
				}
				if v != "ddd" {
					waitTreeRound(t, p)
				}
			}
			waitSync(t, s, "review")
			waitSync(t, p[0], "review")
			readTreeFixture(t, dirs[1], "f", "ccc")
			list, err := s.ListSyncBackups("notes")
			if err != nil || len(list) != 2 {
				t.Fatal(list, err)
			}
			for _, bad := range []string{"binding", "size", "path", "mtime"} {
				b := list[0]
				switch bad {
				case "binding":
					b.Binding += "x"
				case "size":
					b.Bytes++
				case "path":
					b.PathSHA256 = "../escape"
				case "mtime":
					b.Modified = b.Modified.Add(time.Second)
				}
				if s.DeleteSyncBackup("notes", b) == nil {
					t.Fatal(bad)
				}
			}
			if err := s.DeleteSyncBackup("notes", list[0]); err != nil {
				t.Fatal(err)
			}
			if err := s.DeleteSyncBackup("notes", list[0]); err == nil {
				t.Fatal("deleted twice")
			}
			if err := s.ArmSync("notes"); err != nil {
				t.Fatal(err)
			}
			if err := p[0].RetrySync("notes"); err != nil {
				t.Fatal(err)
			}
			waitTreeRound(t, p)
			readTreeFixture(t, dirs[1], "f", "ddd")
			after, err := s.ListSyncBackups("notes")
			if err != nil || len(after) != 2 || after[0] != list[1] && after[1] != list[1] {
				t.Fatal(after, err)
			}
		})
	}
}

func TestSyncTwoWayHistoryBoundary(t *testing.T) {
	if os.Getenv("TAILSHARE_HISTORY_BOUNDARY") != "1" {
		t.Skip("creates 4095 backup files")
	}
	p, dirs, _ := duplexPair(t, nil)
	versions := p[1].sync.tasks[0].path + ".versions"
	for i := range syncTreeMax {
		treePut(t, versions, backupName(strconv.Itoa(i), treeEntry("old")), "old")
	}
	for _, dir := range dirs {
		treePut(t, dir, "doc", "before")
	}
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	waitTreeRound(t, p)
	treePut(t, dirs[0], "doc", "after")
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	for _, s := range p {
		waitSync(t, s, "review")
	}
	list, err := p[1].ListSyncBackups("notes")
	if err != nil || len(list) != syncTreeMax {
		t.Fatal(len(list), err)
	}
	if err := p[1].DeleteSyncBackup("notes", list[0]); err != nil {
		t.Fatal(err)
	}
	if err := p[1].ArmSync("notes"); err != nil {
		t.Fatal(err)
	}
	if err := p[0].RetrySync("notes"); err != nil {
		t.Fatal(err)
	}
	waitTreeRound(t, p)
	readTreeFixture(t, dirs[1], "doc", "after")
}

func TestSyncReauditPendingDelete(t *testing.T) {
	p, _, _ := duplexPair(t, nil)
	s := p[0]
	dir := s.sync.tasks[0].path + ".versions"
	archive := treePut(t, dir, backupName("x", treeEntry("old")), "old")
	stage := filepath.Join(dir, ".pending-orphan")
	if err := os.Link(archive, stage); err != nil {
		t.Fatal(err)
	}
	other := treePut(t, dir, ".pending-other", "other")
	list, err := s.ListSyncBackups("notes")
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if err = s.DeleteSyncBackup("notes", list[0]); err != nil {
		t.Fatal(err)
	}
	treeCheck(t, other, "other")
	if _, err = os.Lstat(stage); !os.IsNotExist(err) {
		t.Fatal("stage remains", err)
	}
}

func TestSyncReauditQuotaBeforeConsent(t *testing.T) {
	var calls atomic.Int32
	p, dirs, _ := duplexPair(t, func(i int, c *Config) {
		if i == 1 {
			cfg := c.Sync.Plans[0].TwoWay
			cfg.HistoryBytes = 2
			cfg.Confirm = func(context.Context, SyncReview) bool { calls.Add(1); return true }
		}
	})
	for _, d := range dirs {
		treePut(t, d, "doc", "old")
	}
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	waitTreeRound(t, p)
	calls.Store(0)
	treePut(t, dirs[0], "doc", "new")
	treePut(t, dirs[1], "other", "reverse")
	if err := p[0].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	waitSync(t, p[1], "review")
	if calls.Load() != 0 {
		t.Fatal("requested approval with insufficient backup quota")
	}
	if _, err := os.Stat(filepath.Join(dirs[0], "other")); !os.IsNotExist(err) {
		t.Fatal("reverse commit", err)
	}
}

func TestSyncReauditPauseBudget(t *testing.T) {
	s, task := treeFixture(t)
	task.busyRetries = 3
	if err := s.PauseSync("notes"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResumeSync("notes"); err != nil {
		t.Fatal(err)
	}
	if task.busyRetries != 0 {
		t.Fatal(task.busyRetries)
	}
}

func TestSyncReauditConflictParent(t *testing.T) {
	x, y := treeEntry("x"), treeEntry("y")
	if x.SHA > y.SHA {
		x, y = y, x
	}
	child := "doc.conflict-" + y.SHA[:12] + "/file"
	base := treeIndex(syncTree{child: x})
	a := treeManifest{Limit: 100, Delete: true, Base: treeDigest(base), Files: syncTree{"doc": x, child: x}}
	b := treeManifest{Limit: 100, Delete: true, Base: a.Base, Files: syncTree{"doc": y}}
	if _, _, err := reconcileTrees(a, b, base); err != ts.ErrFile {
		t.Fatal("conflict overwrites directory", err)
	}
	a.Files = syncTree{"doc": x}
	b.Files = syncTree{"doc": y, "other": {x.SHA, 2}}
	for range 2 {
		if _, _, err := reconcileTrees(a, b, nil); err != ts.ErrProtocol {
			t.Fatal(err)
		}
		a, b = b, a
	}
}
