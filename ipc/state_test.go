package ipc

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	ts "github.com/bropines/tailshare"
)

func stateClient(t *testing.T, capacity int) (*client, *Jobs, Config) {
	j := new(Jobs)
	if err := j.EnableState(RuntimeState{Workers: 1, WorkerCeiling: 2, Transport: "tcp"}, capacity); err != nil {
		t.Fatal(err)
	}
	cfg := Config{SessionRole: "control", State: true, Jobs: j}
	return start(t, cfg), j, cfg
}

func decodeResult[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func stateRequest(id int, epoch string, revision uint64) string {
	return fmt.Sprintf(`{"v":1,"id":%d,"method":"state.watch","epoch":"%s","revision":%d}`, id, epoch, revision)
}

func TestStateFreezeReplayAndExpiry(t *testing.T) {
	c, j, cfg := stateClient(t, 7)
	for i := range 7 {
		if err := j.Set(Job{Handle: fmt.Sprint(i), State: "running", Total: 10}); err != nil {
			t.Fatal(err)
		}
	}
	p := decodeResult[statePage](t, c.call(`{"v":1,"id":1,"method":"state.snapshot"}`, "ok"))
	if p.Revision != 7 || len(p.Items) != 6 || p.Next != 6 || !ValidOperation(p.Epoch) {
		t.Fatal(p)
	}
	j.Observe("0", ts.Event{Type: "progress", Done: 1, Total: 10})
	if err := j.Remove("6"); err != nil {
		t.Fatal(err)
	}
	changed := p.State
	changed.Transport = "quic"
	if err := j.PublishState(changed); err != nil {
		t.Fatal(err)
	}
	next := decodeResult[statePage](t, c.call(fmt.Sprintf(`{"v":1,"id":2,"method":"state.snapshot","epoch":"%s","revision":7,"offset":6}`, p.Epoch), "ok"))
	if next.State != p.State || len(next.Items) != 1 || next.Items[0].Handle != "6" || next.Next != 0 {
		t.Fatal(next)
	}
	c.cancel()
	for i := range 4 {
		if err := j.Set(Job{Handle: fmt.Sprint(i), State: "paused"}); err != nil {
			t.Fatal(err)
		}
	}
	resumed := start(t, cfg)
	b := decodeResult[stateBatch](t, resumed.call(stateRequest(1, p.Epoch, 7), "ok"))
	if !b.More || b.Revision != 13 || len(b.Changes) != 6 || b.Changes[0].Job.Done != 1 || b.Changes[1].Remove != "6" || b.Changes[2].State != changed {
		t.Fatal(b)
	}
	b = decodeResult[stateBatch](t, resumed.call(stateRequest(2, p.Epoch, b.Revision), "ok"))
	if b.More || b.Revision != 14 || len(b.Changes) != 1 || b.Changes[0].Job.Handle != "3" {
		t.Fatal(b)
	}
	resumed.call(stateRequest(3, p.Epoch, 6), "expired")
	resumed.call(stateRequest(4, p.Epoch, 15), "expired")
	resumed.call(stateRequest(5, newEpoch(), 7), "expired")
	resumed.call(fmt.Sprintf(`{"v":1,"id":6,"method":"state.snapshot","epoch":"%s","revision":7,"offset":6}`, p.Epoch), "expired")
}

func TestStateWatchCancellationAndRole(t *testing.T) {
	c, j, _ := stateClient(t, 1)
	p := decodeResult[statePage](t, c.call(`{"v":1,"id":1,"method":"state.snapshot"}`, "ok"))
	c.send(stateRequest(2, p.Epoch, 0))
	c.call(`{"v":1,"id":3,"method":"jobs.watch","revision":0}`, "busy")
	c.send(`{"v":1,"id":4,"method":"cancel","target":2}`)
	a, b := c.read(), c.read()
	if a.ID > b.ID {
		a, b = b, a
	}
	if a.ID != 2 || a.Code != "cancelled" || b.Code != "ok" {
		t.Fatal(a, b)
	}
	observer := start(t, Config{SessionRole: "observe", Jobs: j})
	observer.call(stateRequest(1, p.Epoch, 0), "rejected")
	observer.call(`{"v":1,"id":2,"method":"state.snapshot"}`, "rejected")
	if (&Config{SessionRole: "observe", Jobs: j, State: true}).validate() {
		t.Fatal("state exposed to observer")
	}
	p.State.Online = true
	c.send(stateRequest(5, p.Epoch, 0))
	if err := j.PublishState(p.State); err != nil {
		t.Fatal(err)
	}
	if got := c.read(); got.ID != 5 || got.Code != "ok" {
		t.Fatal(got)
	}
	if _, rev := j.Snapshot(); rev != 0 {
		t.Fatal("legacy stream woke on config")
	}
}

func TestStateCapacityAndEnvelope(t *testing.T) {
	c, j, _ := stateClient(t, 16)
	p := decodeResult[statePage](t, c.call(`{"v":1,"id":1,"method":"state.snapshot"}`, "ok"))
	tok := strings.Repeat("x", 64)
	for i := range 7 {
		err := j.Set(Job{Handle: tok[1:] + fmt.Sprint(i), Peer: tok, Code: tok, State: tok, Kind: tok[:16], Done: math.MaxInt64, Total: math.MaxInt64, BytesPerSecond: math.MaxInt64, Window: math.MaxInt, Retries: math.MaxInt})
		if err != nil {
			t.Fatal(err)
		}
	}
	c.call(stateRequest(2, p.Epoch, 0), "ok")
	c.call(`{"v":1,"id":3,"method":"state.snapshot"}`, "ok")
	for _, line := range []string{
		`{"v":1,"id":1,"method":"state.watch","revision":0}`,
		`{"v":1,"id":1,"method":"state.watch","epoch":"123","revision":0}`,
		`{"v":1,"id":1,"method":"state.snapshot","revision":1,"offset":2}`,
		`{"v":1,"id":1,"method":"jobs.watch","epoch":"123","revision":0}`,
	} {
		if _, ok := decode([]byte(line)); ok {
			t.Fatal(line)
		}
	}
	for _, capacity := range []int{-1, 0, 1025} {
		if err := new(Jobs).EnableState(p.State, capacity); err != ts.ErrProtocol {
			t.Fatal(err)
		}
	}
	j.mu.Lock()
	j.log.revision = (1 << 53) - 1
	j.mu.Unlock()
	if err := j.Remove(tok[1:] + "0"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.stateWatch(context.Background(), request{epoch: p.Epoch}); err != ts.ErrExpired {
		t.Fatal(err)
	}
}
