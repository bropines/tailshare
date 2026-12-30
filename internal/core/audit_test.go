package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestAuditProbeRetry(t *testing.T) {
	for _, cause := range []error{io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, ErrUntrusted} {
		t.Run(cause.Error(), func(t *testing.T) {
			a, _ := pair(t, 0, -1)
			a.cfg.Dial = func(context.Context, string) (net.Conn, error) { return nil, fmt.Errorf("adapter: %w", cause) }
			q := openTestQueue(t, a)
			queueFile(t, q, 0, time.Time{})
			j, err := q.RunNext(context.Background())
			if !errors.Is(err, cause) || (j.State == "pending") == (cause == ErrUntrusted) {
				t.Fatal(j.State, err)
			}
		})
	}
}
func TestAuditWrappedErrors(t *testing.T) {
	for _, cause := range []error{ErrUntrusted, ErrRejected, ErrFile, ErrExpired, ErrProtocol, ErrClosed} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		err := retry(ctx, func() error { return fmt.Errorf("adapter: %w", cause) })
		cancel()
		if !errors.Is(err, cause) {
			t.Errorf("%v: %v", cause, err)
		}
	}
}
func TestAuditReceiptClock(t *testing.T) {
	_, b := receiptPair(t)
	id, _ := newID()
	path := b.receiptPath("peer", b.cfg.Pin("peer"), id)
	for _, skew := range []time.Duration{time.Minute, 6 * time.Minute} {
		body := fmt.Sprintf("%d:%s:", time.Now().Add(skew).Unix(), id)
		if err := os.WriteFile(path, []byte(body+"\n"+digest([]byte(filepath.Base(path)+body))), 0600); err != nil {
			t.Fatal(err)
		}
		_, found, err := b.readReceipt(path)
		if found != (skew == time.Minute) || found != (err == nil) {
			t.Error(skew, found, err)
		}
	}
}

func TestDriveWaitsForFastBuffer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := NewResourceBudget(ResourceLimits{BufferBytes: chunkSize})
	if err != nil {
		t.Fatal(err)
	}
	src := driveFixture(t, []byte("test"))
	var d *Drive
	a, b := pairConfigured(t, 0, -1, [2]int{1, 1}, func(i int, c *Config) {
		if i == 1 {
			d, err = NewDrive(ctx, src, map[string]string{"peer": c.Pin("peer")})
			if err != nil {
				t.Fatal(err)
			}
			c.Drive = d
			c.Resources = r
		}
	})
	remote, err := a.OpenDrive(ctx, d.ID(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	held, err := r.buffer(ctx, b.ctx, chunkSize, false)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	data := make([]byte, 4)
	go func() { _, err := remote.ReadAtContext(ctx, data, 0); result <- err }()
	for r.Stats().BufferWaiters == 0 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-result:
			t.Fatal("premature return", err)
		case <-time.After(time.Millisecond):
		}
	}
	if r.Stats().Uploads != 0 {
		t.Fatal("waiting with upload slot held")
	}
	r.put(held)
	if err := <-result; err != nil || string(data) != "test" {
		t.Fatal(err, string(data))
	}
}

func TestBufferExpiryChecksLatestDeadline(t *testing.T) {
	var r ResourceBudget
	b, err := r.buffer(context.Background(), context.Background(), chunkSize, false)
	if err != nil {
		t.Fatal(err)
	}
	r.put(b)
	r.expireBuffers()
	if r.Stats().IdleBytes != chunkSize {
		t.Fatal("stale timer dropped fresh buffer")
	}
	r.mu.Lock()
	r.idleUntil = time.Now().Add(-time.Second)
	r.mu.Unlock()
	r.expireBuffers()
	if r.Stats().IdleBytes != 0 {
		t.Fatal("expired buffer retained")
	}
}

func TestReceiptVisibleInsideReceived(t *testing.T) {
	var receiver *Engine
	result := make(chan error, 1)
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i != 1 {
			return
		}
		c.ReceiptDir = filepath.Join(t.TempDir(), "receipts")
		emit := c.Event
		c.Event = func(ev Event) {
			if ev.Type == "received" {
				items, err := os.ReadDir(c.ReceiptDir)
				if err == nil && len(items) != 1 {
					err = ErrFile
				}
				if err == nil {
					_, found, e := receiver.readReceipt(filepath.Join(c.ReceiptDir, items[0].Name()))
					err = e
					if !found && err == nil {
						err = ErrOffer
					}
				}
				result <- err
			}
			emit(ev)
		}
	})
	receiver = b.Engine
	f := driveFixture(t, []byte("receipt"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sent := make(chan error, 1)
	go func() { sent <- a.SendOpenFile(ctx, "peer", f, "file", "") }()
	if err := b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestCloseWaitsForFinalReceiptEvent(t *testing.T) {
	checkCloseDuringReception(t, false)
}

func TestCloseWaitsForCancelledReception(t *testing.T) {
	checkCloseDuringReception(t, true)
}

func checkCloseDuringReception(t *testing.T, beforePublish bool) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i != 1 {
			return
		}
		c.ReceiptDir = filepath.Join(t.TempDir(), "receipts")
		if beforePublish {
			// Hold the receiver before publication while Close cancels it.
			c.MarkFile = func(string) error {
				close(entered)
				<-release
				return nil
			}
			return
		}
		emit := c.Event
		c.Event = func(ev Event) {
			if ev.Type == "received" {
				close(entered)
				<-release
			}
			emit(ev)
		}
	})
	f := driveFixture(t, []byte("final"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sent := make(chan error, 1)
	go func() { sent <- a.SendOpenFile(ctx, "peer", f, "file", "") }()
	if err := b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	done := make(chan struct{})
	go func() { b.Close(); close(done) }()
	<-b.Engine.ctx.Done()
	select {
	case <-done:
		t.Fatal("Close returned while the reception was still active")
	case <-time.After(25 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	if err := <-sent; beforePublish && err == nil {
		t.Fatal("cancelled reception reported success")
	}
	if beforePublish {
		if ev := fileResult(t, b); ev.Type != "cancelled" {
			t.Fatal(ev)
		}
	}
}

func TestRejectSharedWritableInbox(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	d := t.TempDir()
	if err := os.Chmod(d, 0770); err != nil {
		t.Fatal(err)
	}
	if err := prepareStorage(&Config{ReceiveDir: d}); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
}
