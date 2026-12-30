//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

func syncFixture(t *testing.T) *fixture {
	t.Helper()
	f := makeFixture(t)
	f.cfg.ExclusiveProfile = true
	f.cfg.Sync = &SyncConfig{Plans: []SyncPlan{{ID: "notes", Peer: "other", Pin: ts.Fingerprint(f.peer), Directory: t.TempDir(), MaxBytes: 1 << 20}},
		Allow: func(context.Context, SyncPlan) bool { return true }}
	return f
}
func waitSync(t *testing.T, s *Service, state string) ipc.Job {
	t.Helper()
	end := time.Now().Add(6 * time.Second)
	for {
		j, ok := s.jobs.Get("sync-notes")
		if ok && j.State == state {
			return j
		}
		if time.Now().After(end) {
			t.Fatalf("expected %q, got %+v", state, j)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
func startSyncTest(t *testing.T, s *Service) func() {
	t.Helper()
	end := make(chan struct{})
	go func() {
		defer close(end)
		if err := s.Run(context.Background()); err != nil && !errors.Is(err, ts.ErrClosed) {
			t.Error(err)
		}
	}()
	closeService := func() {
		s.Close()
		select {
		case <-end:
		case <-time.After(5 * time.Second):
			t.Fatal("shutdown blocked")
		}
	}
	t.Cleanup(closeService)
	return closeService
}
func batch(t *testing.T, f *fixture, n int) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-f.events:
			switch ev.Type {
			case "offer":
				if ev.Kind != "batch" || ev.Count != n {
					t.Fatal(ev)
				}
				if err := f.recv.Accept(ev.ID); err != nil {
					t.Fatal(err)
				}
			case "received":
				return ev.Path
			case "progress":
			default:
				t.Fatal(ev)
			}
		case <-deadline:
			t.Fatal("batch timeout")
		}
	}
}
func TestSyncIncrementalRestart(t *testing.T) {
	f := syncFixture(t)
	src := f.cfg.Sync.Plans[0].Directory
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("stable", "same")
	write("private.txt", "first")
	s := f.service(t)
	if err := s.NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = f.service(t)
	waitSync(t, s, "pending")
	stop := startSyncTest(t, s)
	path := batch(t, f, 2)
	if data, err := os.ReadFile(filepath.Join(path, "private.txt")); err != nil || string(data) != "first" {
		t.Fatal(err)
	}
	waitSync(t, s, "idle")
	stop()
	// Keep length and mtime identical. The file hash must still change.
	stat, err := os.Stat(filepath.Join(src, "private.txt"))
	if err != nil {
		t.Fatal(err)
	}
	write("private.txt", "other")
	if err = os.Chtimes(filepath.Join(src, "private.txt"), stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	s = f.service(t)
	s.NotifyNetwork(false)
	startSyncTest(t, s)
	if err = s.NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if j, _ := s.jobs.Get("sync-notes"); j.State != "pending" {
		t.Fatal(j)
	}
	s.NotifyNetwork(true)
	path = batch(t, f, 1)
	if data, err := os.ReadFile(filepath.Join(path, "private.txt")); err != nil || string(data) != "other" {
		t.Fatal(err)
	}
	waitSync(t, s, "idle")
	if err = s.NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	waitSync(t, s, "idle")
	select {
	case ev := <-f.events:
		t.Fatal("unexpected retransmission", ev)
	default:
	}
	data, err := os.ReadFile(s.sync.tasks[0].path)
	if err != nil || strings.Contains(string(data), "private.txt") || strings.Contains(string(data), src) {
		t.Fatal("journal leaks path", err)
	}
}
func TestSyncTimerAndCoalescing(t *testing.T) {
	f := syncFixture(t)
	p := &f.cfg.Sync.Plans[0]
	p.Start = time.Now().Add(40 * time.Millisecond)
	p.Interval = time.Second
	started := make(chan int, 5)
	release := make(chan struct{})
	var runs, active atomic.Int32
	p.Exchange = func(ctx context.Context, _ *ts.Engine, _ SyncPlan) error {
		if active.Add(1) != 1 {
			t.Error("overlapping runs")
		}
		defer active.Add(-1)
		n := int(runs.Add(1))
		started <- n
		if n == 1 || n >= 3 {
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	s := f.service(t)
	stop := startSyncTest(t, s)
	expect := func(n int) {
		t.Helper()
		select {
		case got := <-started:
			if got != n {
				t.Fatal(got)
			}
		case <-time.After(4 * time.Second):
			t.Fatal(n)
		}
	}
	expect(1)
	for range 1000 {
		if err := s.NotifySync("notes"); err != nil {
			t.Fatal(err)
		}
	}
	release <- struct{}{}
	expect(2)
	waitSync(t, s, "idle")
	select {
	case <-started:
		t.Fatal("second trailing scan")
	case <-time.After(400 * time.Millisecond):
	}
	expect(3)
	if err := s.PauseSync("notes"); err != nil {
		t.Fatal(err)
	}
	waitSync(t, s, "paused")
	stop()
	s = f.service(t)
	waitSync(t, s, "paused")
	if s.NotifySync("notes") != ts.ErrBusy {
		t.Fatal("paused plan accepted event")
	}
	startSyncTest(t, s)
	if err := s.ResumeSync("notes"); err != nil {
		t.Fatal(err)
	}
	expect(4)
}
func TestSyncIPCRolesAndReview(t *testing.T) {
	f := syncFixture(t)
	f.cfg.IPC.SessionInfo = true
	f.cfg.IPC.AllowObservers = true
	f.cfg.Sync.Control = func(ctx context.Context, action, id, peer string) bool {
		return ClientFingerprint(ctx) == ts.Fingerprint(f.client) && peer == "other" && id == "sync-notes" && action != "sync_resume"
	}
	var allow atomic.Bool
	f.cfg.Sync.Allow = func(context.Context, SyncPlan) bool { return allow.Load() }
	s := f.service(t)
	startSyncTest(t, s)
	ctrl, _, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	obs, _, err := attach(t, s, f.reader, f.server)
	if err != nil {
		t.Fatal(err)
	}
	const run = `"method":"host.sync_run","peer":"phone","handle":"sync-notes"`
	if got := call(t, obs, 1, run); got.Code != "untrusted" {
		t.Fatal(got)
	}
	if got := call(t, ctrl, 1, run); got.Code != "ok" {
		t.Fatal(got)
	}
	if j := waitSync(t, s, "review"); j.Code != "rejected" {
		t.Fatal(j)
	}
	if got := call(t, obs, 2, `"method":"job.get","handle":"sync-notes"`); got.Result.State != "review" {
		t.Fatal(got)
	}
	if got := call(t, ctrl, 2, run); got.Code != "busy" {
		t.Fatal(got)
	}
	allow.Store(true)
	if got := call(t, ctrl, 3, strings.Replace(run, "sync_run", "sync_retry", 1)); got.Code != "ok" {
		t.Fatal(got)
	}
	waitSync(t, s, "idle")
	if got := call(t, ctrl, 4, strings.Replace(run, "sync_run", "sync_pause", 1)); got.Code != "ok" {
		t.Fatal(got)
	}
	if got := call(t, ctrl, 5, strings.Replace(run, "sync_run", "sync_resume", 1)); got.Code != "rejected" {
		t.Fatal(got)
	}
	if got := call(t, ctrl, 6, strings.Replace(run, "notes", "missing", 1)); got.Code != "rejected" {
		t.Fatal(got)
	}
}
func TestSyncInterruptedRecovery(t *testing.T) {
	f := syncFixture(t)
	s := f.service(t)
	task := s.sync.tasks[0]
	s.Close()
	r := task.record
	r.State = "running"
	if err := writeSync(task.path, r); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(f.cfg.OutboxDir, ".sync-payload-123")
	if err := os.WriteFile(payload, []byte("abandoned"), 0600); err != nil {
		t.Fatal(err)
	}
	s = f.service(t)
	if j := waitSync(t, s, "review"); j.Code != "interrupted" {
		t.Fatal(j)
	}
	if s.ResumeSync("notes") != ts.ErrBusy || s.NotifySync("notes") != ts.ErrBusy {
		t.Fatal("blind restart")
	}
	if _, err := os.Lstat(payload); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	s.Close()
	if err := os.WriteFile(task.path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(f.cfg); !errors.Is(err, ts.ErrFile) {
		t.Fatal(err)
	}
}
func TestSyncGuards(t *testing.T) {
	for i, change := range []func(*Config){
		func(c *Config) { c.Sync.Allow = nil }, func(c *Config) { c.ExclusiveProfile = false }, func(c *Config) { c.Sync.Plans[0].Pin = "bad" },
		func(c *Config) { c.Sync.Plans[0].Directory = c.OutboxDir }, func(c *Config) { c.Sync.Plans[0].Peer = "unknown" },
		func(c *Config) { c.Sync.Plans = append(c.Sync.Plans, c.Sync.Plans[0]) }, func(c *Config) { c.Sync.Plans[0].Interval = -1 },
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			f := syncFixture(t)
			change(&f.cfg)
			if s, err := New(f.cfg); err == nil {
				s.Close()
				t.Fatal("unsafe config")
			}
		})
	}
	for _, reason := range []string{"quota", "pin", "acl", "link", "drive-stage"} {
		t.Run(reason, func(t *testing.T) {
			f := syncFixture(t)
			p := &f.cfg.Sync.Plans[0]
			p.Start = time.Now()
			path := filepath.Join(p.Directory, "file")
			if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
				t.Fatal(err)
			}
			code := "file"
			switch reason {
			case "drive-stage":
				if err := os.Rename(path, filepath.Join(p.Directory, ".ts-write-"+strings.Repeat("a", 32))); err != nil {
					t.Fatal(err)
				}
			case "quota":
				p.MaxBytes = 1
			case "pin":
				p.Pin = strings.Repeat("0", 64)
				code = "untrusted"
			case "acl":
				f.cfg.Engine.Authorize = func(ts.AccessRequest) bool { return false }
				code = "rejected"
			case "link":
				if err := os.Symlink(path, path+"-link"); err != nil {
					t.Skip(err)
				}
			}
			s := f.service(t)
			startSyncTest(t, s)
			if j := waitSync(t, s, "review"); j.Code != code {
				t.Fatal(j)
			}
			select {
			case ev := <-f.events:
				t.Fatal(ev)
			default:
			}
		})
	}
}

func TestSyncCancellationAndPolicy(t *testing.T) {
	f := syncFixture(t)
	p := &f.cfg.Sync.Plans[0]
	if err := os.WriteFile(filepath.Join(p.Directory, "file"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	var revoked atomic.Bool
	f.cfg.Engine.Authorize = func(ts.AccessRequest) bool { return !revoked.Load() }
	p.Start = time.Now()
	s := f.service(t)
	stop := startSyncTest(t, s)
	select {
	case ev := <-f.events:
		if ev.Type != "offer" {
			t.Fatal(ev)
		}
		revoked.Store(true)
		if err := f.recv.Accept(ev.ID); err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("missing offer")
	}
	if j := waitSync(t, s, "review"); j.Code != "rejected" {
		t.Fatal(j)
	}
	if err := s.RetrySync("notes"); err != nil {
		t.Fatal(err)
	}
	if j := waitSync(t, s, "review"); j.Code != "rejected" {
		t.Fatal(j)
	}
	stop()
	entries, err := os.ReadDir(f.cfg.OutboxDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".sync-") {
			t.Fatal("leftover temp", entry.Name())
		}
	}
}

func TestSyncOffByDefault(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	if err := s.NotifySync("notes"); err != ts.ErrRejected {
		t.Fatal(err)
	}
	c, _, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if r := call(t, c, 1, `"method":"host.sync_run","peer":"phone","handle":"sync-notes"`); r.Code != "rejected" {
		t.Fatal(r)
	}
}

func TestSyncCrash(t *testing.T) {
	const flag = "TAILSHARE_SYNC_CRASH_CHILD"
	root := os.Getenv(flag)
	child := root != ""
	if !child {
		root = t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := sharedProfile(t, root)
	cfg.Sync = &SyncConfig{
		Allow: func(context.Context, SyncPlan) bool { return true },
		Plans: []SyncPlan{{ID: "notes", Directory: filepath.Join(root, "data"), Peer: "other", Pin: cfg.Engine.Pin("other"), MaxBytes: 1048576,
			Start: time.Now(), Exchange: func(ctx context.Context, _ *ts.Engine, _ SyncPlan) error {
				if child {
					os.Exit(33)
				}
				t.Error("interrupted exchange was retried without review")
				return nil
			}}},
	}
	if child {
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err = s.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Fatal("missing crash")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSyncCrash$")
	cmd.Env = append(os.Environ(), flag+"="+root, "TMPDIR="+root, "TEMP="+root, "TMP="+root)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 33 {
		t.Fatal(err, string(out))
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if j := waitSync(t, s, "review"); j.Code != "interrupted" {
		t.Fatal(j)
	}
	if err := s.NotifySync("notes"); err != ts.ErrBusy {
		t.Fatal(err)
	}
}

func TestSyncReplacedDuringScan(t *testing.T) {
	f := syncFixture(t)
	path := filepath.Join(f.cfg.Sync.Plans[0].Directory, "notes.txt")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	f.cfg.Sync.Allow = func(context.Context, SyncPlan) bool {
		if calls.Add(1) == 2 {
			if err := os.Rename(path, path+".bak"); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
				t.Error(err)
			}
		}
		return true
	}
	s := f.service(t)
	startSyncTest(t, s)
	if err := s.NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	if j := waitSync(t, s, "review"); calls.Load() != 2 || j.Code != ts.ErrorCode(ts.ErrFile) {
		t.Fatal(j, calls.Load())
	}
	select {
	case e := <-f.events:
		t.Fatal(e)
	default:
	}
}

func TestSyncStorageFaultIsolated(t *testing.T) {
	f := syncFixture(t)
	second := f.cfg.Sync.Plans[0]
	second.ID = "other"
	second.Directory = t.TempDir()
	f.cfg.Sync.Plans = append(f.cfg.Sync.Plans, second)
	s := f.service(t)
	// Fail the journal rename without changing ACLs or simulating full disks.
	path := s.sync.tasks[0].path
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	startSyncTest(t, s)
	if err := s.NotifySync("notes"); err == nil {
		t.Fatal("broken journal accepted event")
	}
	waitSync(t, s, "storage")
	if err := s.RetrySync("notes"); err != ts.ErrFile {
		t.Fatal(err)
	}
	if err := s.NotifySync("other"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		j, ok := s.jobs.Get("sync-other")
		if ok && j.State == "idle" && j.Code == "ok" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(j)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestSyncArmIPCRoles(t *testing.T) {
	f := syncFixture(t)
	f.cfg.IPC.SessionInfo = true
	f.cfg.IPC.AllowObservers = true
	f.cfg.Engine.Authorize = func(ts.AccessRequest) bool { return true }
	f.cfg.Sync.Plans[0].TwoWay = &TwoWaySync{Confirm: func(context.Context, SyncReview) bool { return false }}
	var allow atomic.Bool
	f.cfg.Sync.Control = func(ctx context.Context, action, handle, peer string) bool {
		return allow.Load() && action == "sync_arm" && handle == "sync-notes" && peer == "other" && ClientFingerprint(ctx) == ts.Fingerprint(f.client)
	}
	s := f.service(t)
	startSyncTest(t, s)
	if err := s.PauseSync("notes"); err != nil {
		t.Fatal(err)
	}
	ctrl, _, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	obs, _, err := attach(t, s, f.reader, f.server)
	if err != nil {
		t.Fatal(err)
	}
	const arm = `"method":"host.sync_arm","peer":"phone","handle":"sync-notes"`
	if got := call(t, ctrl, 1, arm); got.Code != "rejected" {
		t.Fatal(got)
	}
	allow.Store(true)
	if got := call(t, obs, 1, arm); got.Code != "untrusted" {
		t.Fatal(got)
	}
	waitSync(t, s, "paused")
	if got := call(t, ctrl, 2, arm); got.Code != "ok" {
		t.Fatal(got)
	}
	waitSync(t, s, "idle")
	if got := call(t, ctrl, 3, arm); got.Code != "busy" {
		t.Fatal(got)
	}
}
