package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func driveWriterPair(t *testing.T, auth func(AccessRequest) bool) (node, node, DriveWriteGrant) {
	t.Helper()
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(_ int, c *Config) { c.Authorize = auth })
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	g := DriveWriteGrant{PeerID: "peer", Pin: b.cfg.Pin("peer"), Share: "Docs", Dir: dir, Quota: 16 << 20, TTL: time.Minute, Approve: func(context.Context, DriveWriteOffer) bool { return true }}
	return a, b, g
}
func allowDriveWrite(r AccessRequest) bool {
	return r.Kind == "drive-write" && r.Name == "Docs" && r.PeerID == "peer" && validDigest(r.Pin) && r.Size >= 0
}

func TestDriveWriteRoundTrip(t *testing.T) {
	a, b, g := driveWriterPair(t, allowDriveWrite)
	ctx := t.Context()
	src := bytes.Repeat([]byte("SDK"), (1<<20)+55)
	f := driveFixture(t, src)
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "x", "", f); !errors.Is(err, ErrDriveUnsupported) {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(g.Dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	name := "sub/ноты.bin"
	var approvals atomic.Int32
	g.Approve = func(_ context.Context, o DriveWriteOffer) bool {
		approvals.Add(1)
		return o.Share == "Docs" && o.PeerID == "peer" && o.Pin == g.Pin && o.Name == name
	}
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	sum, err := a.WriteDrive(ctx, "peer", "Docs", name, "", f)
	if err != nil || sum != digest(src) {
		t.Fatal(sum, err)
	}
	if off, _ := f.Seek(0, 1); off != int64(len(src)) {
		t.Fatal(off)
	}
	check := func(expected []byte) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(g.Dir, name))
		if err != nil || !bytes.Equal(data, expected) {
			t.Fatal(len(data), err)
		}
	}
	check(src)
	empty := driveFixture(t, nil)
	for _, prev := range []string{"", digest([]byte("changed"))} {
		if _, err = a.WriteDrive(ctx, "peer", "Docs", name, prev, empty); !errors.Is(err, ErrDriveConflict) {
			t.Fatal(err)
		}
		check(src)
	}
	if s, err := a.WriteDrive(ctx, "peer", "Docs", name, sum, empty); err != nil || s != digest(nil) {
		t.Fatal(s, err)
	}
	check(nil)
	if approvals.Load() != 4 {
		t.Fatal(approvals.Load())
	}
	b.StopDriveWrites()
	if caps, err := a.PeerCapabilities(ctx, "peer"); err != nil || caps.DriveWrite {
		t.Fatal(caps, err)
	}
}

func TestDriveWriteConflictBeforePayload(t *testing.T) {
	a, b, g := driveWriterPair(t, allowDriveWrite)
	var approvals atomic.Int32
	g.Approve = func(_ context.Context, _ DriveWriteOffer) bool {
		return approvals.Add(1) != 1
	}
	dst := filepath.Join(g.Dir, "x")
	if err := os.WriteFile(dst, []byte("current"), 0600); err != nil {
		t.Fatal(err)
	}
	b.cfg.MarkFile = func(string) error { return os.WriteFile(dst, []byte("changed"), 0600) }
	if err := b.GrantDriveWrites(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	var wire atomic.Int64
	dial := a.cfg.Dial
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		c, err := dial(ctx, id)
		return countedWire{c, &wire}, err
	}
	f := driveFixture(t, bytes.Repeat([]byte{7}, 1<<20))
	for i, prev := range []string{"", "", digest([]byte("stale"))} {
		want := ErrDriveConflict
		if i == 0 {
			want = ErrRejected
		}
		wire.Store(0)
		if _, err := a.WriteDrive(t.Context(), "peer", "Docs", "x", prev, f); !errors.Is(err, want) || approvals.Load() != int32(i+1) || wire.Load() >= 128<<10 {
			t.Fatalf("attempt %d: error %v approvals %d wire %d", i, err, approvals.Load(), wire.Load())
		}
	}
	// The named destination can change after the initial version check.
	if _, err := a.WriteDrive(t.Context(), "peer", "Docs", "x", digest([]byte("current")), f); !errors.Is(err, ErrDriveConflict) {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "changed" {
		t.Fatal(string(got), err)
	}
}

func TestDriveWriteDeny(t *testing.T) {
	ctx := t.Context()
	a, b, g := driveWriterPair(t, nil)
	if err := b.GrantDriveWrites(ctx, g); !errors.Is(err, ErrRejected) {
		t.Fatal(err)
	}
	f := driveFixture(t, []byte("file"))
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "x", "", f); !errors.Is(err, ErrRejected) {
		t.Fatal(err)
	}
	a, b, g = driveWriterPair(t, allowDriveWrite)
	g.Approve = func(context.Context, DriveWriteOffer) bool { return false }
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "..", "/a", "d/../x", "a//b", "a/.ts-write-1", "NUL", "a:b", "x\\y", "a\n", "a\x00b", "a."} {
		if _, err := a.WriteDrive(ctx, "peer", "Docs", name, "", f); !errors.Is(err, ErrFile) {
			t.Fatal(name, err)
		}
	}
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "x", "", f); !errors.Is(err, ErrRejected) {
		t.Fatal(err)
	}
	if _, err := a.WriteDrive(ctx, "peer", "Other", "x", "", f); !errors.Is(err, ErrRejected) {
		t.Fatal(err)
	}
	if _, err := a.WriteDrive(WithTarget(ctx, "peer", strings.Repeat("a", 64)), "peer", "Docs", "x", "", f); !errors.Is(err, ErrUntrusted) {
		t.Fatal(err)
	}
	if items, _ := os.ReadDir(g.Dir); len(items) != 0 {
		t.Fatal(items)
	}
}
func TestDriveWriteQuotaAndEscape(t *testing.T) {
	ctx := t.Context()
	a, b, g := driveWriterPair(t, allowDriveWrite)
	g.Quota = 6
	if err := os.WriteFile(filepath.Join(g.Dir, "old"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	f := driveFixture(t, []byte("file"))
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "x", "", f); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "old", digest([]byte("abc")), f); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(g.Dir, "escape")); err == nil {
		if _, err := a.WriteDrive(ctx, "peer", "Docs", "escape/bad", "", driveFixture(t, nil)); err == nil {
			t.Fatal("symlink accepted")
		}
		if files, _ := os.ReadDir(outside); len(files) > 0 {
			t.Fatal(files)
		}
	}
}
func TestDriveWriteRevokeAndBusy(t *testing.T) {
	a, b, g := driveWriterPair(t, allowDriveWrite)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	active := make(chan struct{})
	g.Approve = func(ctx context.Context, _ DriveWriteOffer) bool { close(active); <-ctx.Done(); return true }
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	f := driveFixture(t, []byte("file"))
	done := make(chan error, 1)
	go func() { _, err := a.WriteDrive(ctx, "peer", "Docs", "x", "", f); done <- err }()
	select {
	case <-active:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "x", "", f); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	b.StopDriveWrites()
	if err := <-done; err == nil {
		t.Fatal("revocation ignored")
	}
	b.Close()
	if files, _ := os.ReadDir(g.Dir); len(files) != 0 {
		t.Fatal(files)
	}
}
func TestDriveWriteCorruptAndRevokedBeforeCommit(t *testing.T) {
	var denied atomic.Bool
	a, b, g := driveWriterPair(t, func(r AccessRequest) bool { return allowDriveWrite(r) && !denied.Load() })
	old := []byte("old contents")
	dst := filepath.Join(g.Dir, "x")
	if err := os.WriteFile(dst, old, 0600); err != nil {
		t.Fatal(err)
	}
	b.cfg.MarkFile = func(string) error { denied.Store(true); return nil }
	if err := b.GrantDriveWrites(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(g.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	c, other := net.Pipe()
	defer c.Close()
	defer other.Close()
	go func() { buf := make([]byte, 1024); other.Read(buf) }()
	o := DriveWriteOffer{"peer", g.Pin, "Docs", "x", digest(old), 3, false}
	if _, err = b.stageDriveWrite(c, strings.NewReader("abc"+digest(old)), b.writeGrant, root, o); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if _, err = a.WriteDrive(t.Context(), "peer", "Docs", "x", digest(old), driveFixture(t, []byte("new"))); !errors.Is(err, ErrRejected) {
		t.Fatal(err)
	}
	b.Close()
	data, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(data, old) {
		t.Fatal(err, string(data))
	}
	if entries, _ := os.ReadDir(g.Dir); len(entries) != 1 {
		t.Fatal(entries)
	}
}

func TestDriveWriteRecoveryAndSeparation(t *testing.T) {
	a, b, g := driveWriterPair(t, allowDriveWrite)
	ctx := t.Context()
	nested := filepath.Join(b.cfg.ReceiveDir, "private")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	overlap := g
	overlap.Dir = nested
	if err := b.GrantDriveWrites(ctx, overlap); err == nil {
		t.Fatal("granted inbox access")
	}
	if !driveOverlaps(b.cfg.ReceiveDir, nested) {
		t.Fatal("reverse overlap")
	}
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(g.Dir, ".ts-write-"+strings.Repeat("a", 32))
	if err := os.WriteFile(stage, []byte("abandoned"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "x", "", driveFixture(t, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphaned stage survived")
	}
	bad := filepath.Join(g.Dir, ".ts-write-"+strings.Repeat("g", 32))
	if err := os.WriteFile(bad, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.WriteDrive(ctx, "peer", "Docs", "next", "", driveFixture(t, nil)); err == nil {
		t.Fatal("unrecognized contents")
	}
	if data, err := os.ReadFile(bad); err != nil || string(data) != "keep" {
		t.Fatal("unrelated file lost")
	}
}

func TestDriveWriteLostAck(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) { driveLostAck(t, false) })
	t.Run("resumable", func(t *testing.T) { driveLostAck(t, true) })
}

func driveLostAck(t *testing.T, resume bool) {
	a, b, g := driveWriterPair(t, allowDriveWrite)
	send := a.WriteDrive
	if resume {
		g.ResumeDir = t.TempDir()
		if err := os.Chmod(g.ResumeDir, 0700); err != nil {
			t.Fatal(err)
		}
		send = a.WriteDriveResumable
	}
	var latest atomic.Pointer[net.Conn]
	dial := a.cfg.Dial
	a.cfg.Dial = func(ctx context.Context, peer string) (net.Conn, error) {
		c, err := dial(ctx, peer)
		if err == nil {
			latest.Store(&c)
		}
		return c, err
	}
	b.cfg.MarkFile = func(string) error { return (*latest.Load()).Close() }
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.GrantDriveWrites(ctx, g); err != nil {
		t.Fatal(err)
	}
	data := []byte("commit without ACK")
	sum, err := send(ctx, "peer", "Docs", "x", "", driveFixture(t, data))
	if sum != digest(data) || !errors.Is(err, ErrDriveUncertain) {
		t.Fatal(sum, err)
	}
	for {
		got, err := os.ReadFile(filepath.Join(g.Dir, "x"))
		if err == nil && bytes.Equal(got, data) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("commit absent", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if resume {
		b.Close()
		if entries, err := os.ReadDir(g.ResumeDir); err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
	}
}

func TestDriveWriteLarge(t *testing.T) {
	v := os.Getenv("TAILSHARE_DRIVE_MIB")
	if v == "" {
		t.Skip("set TAILSHARE_DRIVE_MIB=1..10240")
	}
	mib, err := strconv.Atoi(v)
	if err != nil || mib < 1 || mib > 10240 {
		t.Fatal("invalid MiB")
	}
	n := int64(mib) << 20
	a, b, g := driveWriterPair(t, allowDriveWrite)
	g.Quota = n
	g.TTL = time.Hour
	f := driveFixture(t, []byte("start"))
	if _, err = f.WriteAt([]byte("end"), n-3); err != nil {
		t.Fatal(err)
	}
	hash := func(src *os.File) string {
		h := sha256.New()
		if size, err := io.Copy(h, io.NewSectionReader(src, 0, n+1)); err != nil || size != n {
			t.Fatal(size, err)
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	want := hash(f)
	if err = b.GrantDriveWrites(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := a.WriteDrive(t.Context(), "peer", "Docs", "large", "", f)
	elapsed := time.Since(start)
	if err != nil || got != want {
		t.Fatal(got, err)
	}
	dst, err := os.Open(filepath.Join(g.Dir, "large"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if hash(dst) != want {
		t.Fatal("destination mismatch")
	}
	t.Logf("%d MiB in %v (%.2f MiB/s including commit) SHA256 %s", mib, elapsed, float64(mib)/elapsed.Seconds(), got)
}

func TestDriveWriteMarkMetadata(t *testing.T) {
	a, b, g := driveWriterPair(t, allowDriveWrite)
	var corrupt atomic.Bool
	b.cfg.MarkFile = func(path string) error {
		if corrupt.Load() {
			if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
				return err
			}
		}
		return os.Chtimes(path, time.Unix(1000000000, 0), time.Unix(1000000000, 0))
	}
	if err := b.GrantDriveWrites(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	f := driveFixture(t, []byte("abc"))
	sum, err := a.WriteDrive(t.Context(), "peer", "Docs", "x", "", f)
	if err != nil {
		t.Fatal(err)
	}
	corrupt.Store(true)
	if _, err = a.WriteDrive(t.Context(), "peer", "Docs", "x", sum, f); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(g.Dir, "x"))
	if err != nil || string(got) != "abc" {
		t.Fatal(string(got), err)
	}
}
