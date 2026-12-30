package interop

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func archive(t *testing.T, root, tag, sha string) string {
	t.Helper()
	ref, err := exec.Command("git", "-C", root, "rev-parse", "--verify", tag+"^{commit}").Output()
	require(t, err)
	if strings.TrimSpace(string(ref)) != sha {
		t.Fatal("unexpected tag revision", tag)
	}
	data, err := exec.Command("git", "-C", root, "archive", "--format=tar", sha, "go.mod", "tailshare.go", "internal/core").Output()
	require(t, err)
	tr := tar.NewReader(bytes.NewReader(data))
	dir := t.TempDir()
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		require(t, err)
		if !filepath.IsLocal(h.Name) {
			t.Fatal("nonlocal path in archive")
		}
		path := filepath.Join(dir, h.Name)
		switch h.Typeflag {
		case tar.TypeXGlobalHeader:
			continue
		case tar.TypeDir:
			require(t, os.MkdirAll(path, 0700))
		case tar.TypeReg:
			body, err := io.ReadAll(tr)
			require(t, err)
			require(t, os.WriteFile(path, body, 0600))
		default:
			t.Fatal("unexpected archive entry")
		}
	}
	return dir
}

func build(t *testing.T, dir, variant string) string {
	t.Helper()
	return buildFixture(t, dir, "main", variant)
}

func buildFixture(t *testing.T, dir, entry, variant string) string {
	t.Helper()
	fixture, err := filepath.Abs("testdata")
	require(t, err)
	exe := filepath.Join(t.TempDir(), "peer")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	args := []string{"build", "-mod=readonly", "-o", exe}
	cgo := "0"
	if os.Getenv("INTEROP_RACE") == "1" {
		args = append(args, "-race")
		cgo = "1"
	}
	cmd := exec.Command("go", append(args, filepath.Join(fixture, entry+".go"), filepath.Join(fixture, variant+".go"))...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off", "GOPROXY=off", "GOTOOLCHAIN=local", "CGO_ENABLED="+cgo)
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", variant, err, log)
	}
	return exe
}

func sum(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	require(t, err)
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	require(t, err)
	return fmt.Sprintf("%x", h.Sum(nil))
}

const size = 16<<20 + 12345

func TestInterop(t *testing.T) {
	if os.Getenv("INTEROP_RACE") == "1" {
		t.Setenv("GORACE", "atexit_sleep_ms=0 halt_on_error=1")
	}
	root, err := filepath.Abs("../..")
	require(t, err)
	bins := map[string]string{"current": build(t, root, "current")}
	for tag, sha := range released {
		bins[tag] = build(t, archive(t, root, tag, sha), "legacy")
	}
	src := filepath.Join(t.TempDir(), "source")
	f, err := os.Create(src)
	require(t, err)
	_, err = io.CopyN(f, rand.Reader, size)
	require(t, err)
	require(t, f.Close())
	want := sum(t, src)
	t.Logf("shared fixture: %d bytes sha256=%s", size, want)
	for _, pair := range [][2]string{{"current", "v0.3.6"}, {"v0.3.6", "current"}, {"current", "v0.3.7"}, {"v0.3.7", "current"}, {"current", "current"}} {
		send, recv := pair[0], pair[1]
		for _, mode := range []string{"default", "adaptive", "eco", "adaptive-eco"} {
			t.Run(send+"-to-"+recv+"/"+mode, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				from, to := t.TempDir(), t.TempDir()
				pin, err := exec.CommandContext(ctx, bins[send], "identity", from).Output()
				require(t, err)
				server := exec.CommandContext(ctx, bins[recv], "receive", to, mode, strings.TrimSpace(string(pin)))
				var stderr bytes.Buffer
				server.Stderr = &stderr
				out, err := server.StdoutPipe()
				require(t, err)
				require(t, server.Start())
				defer func() {
					if server.ProcessState == nil {
						cancel()
						_ = server.Wait()
					}
					if stderr.Len() > 0 {
						t.Log(stderr.String())
					}
				}()
				header, err := bufio.NewReader(out).ReadString('\n')
				require(t, err)
				var addr, peerPin string
				_, err = fmt.Sscan(header, &addr, &peerPin)
				require(t, err)
				result, err := exec.CommandContext(ctx, bins[send], "send", from, mode, peerPin, addr, src).CombinedOutput()
				if err != nil {
					t.Fatalf("sender %v: %s", err, result)
				}
				require(t, server.Wait())
				got := sum(t, filepath.Join(to, "result.bin"))
				if got != want {
					t.Fatalf("digest mismatch: %s", got)
				}
				var hashing, requests, unit int
				_, err = fmt.Sscan(string(result), &hashing, &requests, &unit)
				require(t, err)
				expectedHashing, block := 0, 4<<20
				if recv == "v0.3.6" {
					expectedHashing = 1
				}
				if send == "current" && recv == "current" && mode == "adaptive-eco" {
					block = 1 << 20
				}
				// One offer and finish, plus the rejected fast offer on v0.3.6.
				expectedRequests := 2 + expectedHashing + (size+block-1)/block
				if hashing != expectedHashing || requests != expectedRequests || send == "current" && unit != block {
					t.Fatalf("got hashing=%d requests=%d event block=%d, expected %d/%d/%d", hashing, requests, unit, expectedHashing, expectedRequests, block)
				}
				t.Logf("verified SHA-256, one consent, hashing=%d requests=%d block=%d", hashing, requests, block)
			})
		}
	}
}

var released = map[string]string{
	"v0.3.6": "121c479d6dbe2738a4b96649cdb1a5f31fb1f568",
	"v0.3.7": "7b5956fbbf1785a798f11a314d8ebba1bc038d06",
}
