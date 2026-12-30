//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestSyncResumeLostCommitAck(t *testing.T) {
	wire := make(chan net.Conn, 1)
	p, dirs, _ := duplexPair(t, func(i int, c *Config) {
		c.Sync.Plans[0].TwoWay.Resume = true
		// Make the receiving side initiate the round. Closing its own
		// socket before the first commit ACK prevents a queued ACK from
		// racing the injected fault on Windows.
		if i == 1 {
			dial := c.Engine.Dial
			c.Engine.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				conn, err := dial(ctx, id)
				wire <- conn
				return conn, err
			}

			c.Engine.MarkFile = func(_ string) error {
				select {
				case c := <-wire:
					return c.Close()
				default:
					return net.ErrClosed
				}
			}
		}
	})
	data := strings.Repeat("x", 8192)
	writeTreeFixture(t, dirs[0], "x", data)
	if err := p[1].NotifySync("notes"); err != nil {
		t.Fatal(err)
	}
	for _, s := range p {
		waitSync(t, s, "review")
	}
	readTreeFixture(t, dirs[1], "x", data)
	parts, err := p[1].ListSyncPartials("notes")
	if err != nil || len(parts) != 1 || parts[0].Done != int64(len(data)) {
		t.Fatal("before retry", parts, err)
	}
	if err := p[0].ArmSync("notes"); err != nil {
		t.Fatal(err)
	}
	if err := p[1].RetrySync("notes"); err != nil {
		t.Fatal(err)
	}
	waitSync(t, p[1], "idle")
	waitTreeRound(t, p)
	parts, err = p[1].ListSyncPartials("notes")
	if err != nil || len(parts) != 0 {
		t.Fatal("after retry", parts, err)
	}
}
