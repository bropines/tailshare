package interop

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Verify both directions with the real pre-metadata peer, including its
// behavior of closing the connection when a catalog key is unknown.
func TestCatalogInterop(t *testing.T) {
	if os.Getenv("INTEROP_RACE") == "1" {
		t.Setenv("GORACE", "atexit_sleep_ms=0 halt_on_error=1")
	}
	root, err := filepath.Abs("../..")
	require(t, err)
	old := archive(t, root, "v1.0.0-beta.1", "2038bdf5f101550002891db3c08457cd4b2fe8f5")
	bins := map[string]string{
		"beta": buildFixture(t, old, "catalog", "catalog_legacy"),
		"new":  buildFixture(t, root, "catalog", "catalog_current"),
	}
	for _, pair := range [][2]string{{"new", "beta"}, {"beta", "new"}, {"new", "new"}} {
		publisher, reader := pair[0], pair[1]
		t.Run(publisher+"-to-"+reader, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			source, sink := t.TempDir(), t.TempDir()
			pin, err := exec.CommandContext(ctx, bins[reader], "identity", sink).Output()
			require(t, err)
			var stderr bytes.Buffer
			srv := exec.CommandContext(ctx, bins[publisher], "publish", source, strings.TrimSpace(string(pin)))
			srv.Stderr = &stderr
			stdout, err := srv.StdoutPipe()
			require(t, err)
			stdin, err := srv.StdinPipe()
			require(t, err)
			require(t, srv.Start())
			defer func() {
				stdin.Close()
				if err := srv.Wait(); err != nil {
					t.Errorf("publisher %v %s", err, stderr.String())
				}
			}()
			info, err := bufio.NewReader(stdout).ReadString('\n')
			require(t, err)
			fields := strings.Fields(info)
			if len(fields) != 2 {
				t.Fatal("missing address or fingerprint")
			}
			result, err := exec.CommandContext(ctx, bins[reader], "read", sink, fields[1], fields[0]).CombinedOutput()
			if err != nil {
				t.Fatalf("reader %v %s", err, result)
			}
			expected := "legacy"
			if publisher == "new" && reader == "new" {
				expected = "timed"
			}
			if strings.TrimSpace(string(result)) != expected {
				t.Fatalf("got %q, want %s", result, expected)
			}
		})
	}
}
