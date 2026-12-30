package main

import (
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/bropines/tailshare"
)

// Keep only the newest sample while stderr is busy. Event is called under
// the engine lock, so it must never do I/O or wait for the output writer.
func progressSink(w io.Writer) (func(tailshare.Event), func()) {
	var mu sync.Mutex
	var last *tailshare.Event
	wake := make(chan struct{}, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	flush := func() {
		mu.Lock()
		ev := last
		last = nil
		mu.Unlock()
		if ev != nil {
			_ = json.NewEncoder(w).Encode(uiMsg{"type": ev.Type, "done": ev.Done, "total": ev.Total, "speed": ev.BytesPerSecond, "eta": ev.ETASeconds, "outgoing": ev.Outgoing, "payload": ev.PayloadBytes, "reused": ev.ReusedBytes, "window": ev.Window, "retries": ev.Retries})
		}
	}
	go func() {
		defer close(done)
		for {
			select {
			case <-wake:
				flush()
			case <-stop:
				flush()
				return
			}
		}
	}()
	return func(ev tailshare.Event) {
			if ev.Type != "progress" && ev.Type != "hashing" {
				return
			}
			mu.Lock()
			last = &ev
			mu.Unlock()
			select {
			case wake <- struct{}{}:
			default:
			}
		}, func() {
			close(stop)
			// This sink belongs to a one-shot process. An unread diagnostic pipe
			// must not suppress a successful exit after the final receipt.
			select {
			case <-done:
			case <-time.After(time.Second):
			}
		}
}
