package daemon

import (
	"context"
	ts "github.com/bropines/tailshare"
	"net"
	"os"
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

// Optional soak for repeated authenticated UI attaches. The UI lifetime must
// not leak background workers or file descriptors into the resident service.
func TestDaemonSoak(t *testing.T) {
	raw := os.Getenv("TAILSHARE_SOAK")
	if raw == "" {
		t.Skip("set TAILSHARE_SOAK=24h and go test -timeout=25h")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 {
		t.Fatal(raw)
	}
	f := makeFixture(t)
	s := f.service(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- s.Run(ctx) }()
	defer func() { s.Close(); <-stopped }()
	run := func(t *testing.T) {
		c, closed, err := attach(t, s, f.client, f.server)
		if err != nil {
			t.Fatal(err)
		}
		if r := call(t, c, 1, `"method":"jobs.snapshot"`); r.Code != "ok" {
			t.Fatal(r)
		}
		c.Close()
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
	}
	// Keep one test scope and explicitly release contexts on each iteration.
	once := func() {
		sub, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		left, right := net.Pipe()
		finish := make(chan error, 1)
		go func() { finish <- s.ServeIPC(sub, left) }()
		c, err := Authenticate(sub, right, f.client, ts.Fingerprint(f.server))
		if err != nil {
			t.Fatal(err)
		}
		if r := call(t, c, 1, `"method":"jobs.snapshot"`); r.Code != "ok" {
			t.Fatal(r)
		}
		c.Close()
		if err := <-finish; err != nil {
			t.Fatal(err)
		}
	}
	run(t)
	snapshot := func() (int, int, uint64) {
		debug.FreeOSMemory()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		fds, _ := os.ReadDir("/proc/self/fd")
		return runtime.NumGoroutine(), len(fds), m.HeapAlloc
	}
	for i := 0; i < 20; i++ {
		once()
	}
	g, fd, heap := snapshot()
	end := time.Now().Add(duration)
	count := 0
	for time.Now().Before(end) {
		once()
		count++
		if duration >= time.Hour {
			time.Sleep(250 * time.Millisecond)
		}
	}
	g2, fd2, heap2 := snapshot()
	t.Logf("sessions=%d goroutines=%d→%d descriptors=%d→%d live heap after GC=%d→%d", count, g, g2, fd, fd2, heap, heap2)
	if g2 > g+5 || fd2 > fd+3 || heap2 > heap+8<<20 {
		t.Error("unexpected retained resources")
	}
}
