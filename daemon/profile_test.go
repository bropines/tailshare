//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func sharedProfile(t *testing.T, root string) Config {
	t.Helper()
	f := makeFixture(t)
	key, err := ts.LoadIdentity(filepath.Join(root, "sender.pem"))
	if err != nil {
		t.Fatal(err)
	}
	dest, err := ts.LoadIdentity(filepath.Join(root, "receiver.pem"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.cfg
	cfg.Engine.Certificate = key
	cfg.Engine.Pin = func(string) string { return ts.Fingerprint(dest) }
	cfg.OutboxDir = filepath.Join(root, "queue")
	cfg.ExclusiveProfile = true
	return cfg
}

// The child owns a real queued snapshot. Its parent kills it without Close.
func TestExclusiveProfileProcess(t *testing.T) {
	const flag = "TAILSHARE_CHILD_PROFILE_TEST"
	if root := os.Getenv(flag); root != "" {
		cfg := sharedProfile(t, root)
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		f, name, err := cfg.Open(context.Background(), "other", "picker")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		j, err := s.Enqueue(context.Background(), "other", f, name, time.Time{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(j.ID)
		time.Sleep(30 * time.Second)
		return
	}
	root := t.TempDir()
	cfg := sharedProfile(t, root)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestExclusiveProfileProcess$")
	cmd.Env = append(os.Environ(), flag+"="+root, "TMPDIR="+root, "TEMP="+root, "TMP="+root)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	scan := bufio.NewScanner(out)
	if !scan.Scan() || len(scan.Text()) != 32 {
		t.Fatalf("child did not enqueue: %q, %v", scan.Text(), scan.Err())
	}
	id := scan.Text()
	// Recovery must not even clean temporary files while the owner is alive.
	tmp := filepath.Join(cfg.OutboxDir, ".tailshare-queue-123")
	if err = os.WriteFile(tmp, []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	if other, err := New(cfg); !errors.Is(err, ts.ErrBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("duplicate profile owner: %v", err)
	}
	if _, err = os.Stat(tmp); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err == nil {
		t.Fatal("child unexpectedly exited cleanly")
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	jobs, err := s.queue.Jobs()
	if err != nil || len(jobs) != 1 || jobs[0].ID != id || jobs[0].State != "pending" {
		t.Fatal(jobs, err)
	}
	if _, err = os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan temporary file", err)
	}
}

func TestExclusiveProfileLifecycle(t *testing.T) {
	cfg := makeFixture(t).cfg
	cfg.ExclusiveProfile = true
	valid := cfg.Quota
	cfg.Quota = 0
	if _, err := New(cfg); err == nil {
		t.Fatal("invalid quota accepted")
	}
	cfg.Quota = valid
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.beginWork() {
		t.Fatal("not admitted")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if s.beginWork() {
		t.Fatal("work after close")
	}
	if _, err = New(cfg); !errors.Is(err, ts.ErrBusy) {
		t.Fatal("released before drain", err)
	}
	s.endWork()
	select {
	case <-s.ProfileReleased():
	case <-time.After(time.Second):
		t.Fatal("lease never released")
	}
	again, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	cfg.OutboxDir = ""
	if _, err = New(cfg); !errors.Is(err, ts.ErrFile) {
		t.Fatal(err)
	}
	cfg.ExclusiveProfile = false
	plain, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if plain.ProfileReleased() != nil {
		t.Fatal("lock enabled by default")
	}
}

func TestExclusiveProfileCanonicalPath(t *testing.T) {
	cfg := makeFixture(t).cfg
	cfg.ExclusiveProfile = true
	dir := cfg.OutboxDir
	parent := filepath.Dir(dir)
	for _, p := range []string{dir, filepath.Join(parent, "other", "nested"), filepath.Join(parent, "other", "queue")} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(filepath.Join(parent, "other", "nested"), link); err != nil {
		t.Skip(err)
	}
	cfg.OutboxDir = link + "/../queue"
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg.OutboxDir = dir
	other, err := New(cfg)
	if other != nil {
		other.Close()
	}
	if !errors.Is(err, ts.ErrBusy) {
		t.Fatal("the locked directory differs from the queue", err)
	}
}
