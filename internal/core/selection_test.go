package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSelectionRoundTrip(t *testing.T) {
	for _, selectable := range []bool{false, true} {
		a, b := pair(t, 0, -1)
		f := filepath.Join(t.TempDir(), "example")
		if err := os.WriteFile(f, []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
		items := []Item{{Name: "folder/one", Path: f}, {Name: "folder/two", Path: f}}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		result := make(chan error, 1)
		var names []string
		go func() {
			if !selectable {
				result <- a.SendBatch(ctx, "peer", items)
				return
			}
			var err error
			names, err = a.SendSelectableBatch(ctx, "peer", items)
			result <- err
		}()
		ev := b.next(t, "offer")
		list, can, err := b.BatchItems(ev.ID)
		if err != nil || can != selectable || len(list) != 2 || list[1].Name != "folder/two" {
			t.Fatal(list, can, err)
		}
		for _, bad := range [][]int{nil, {1, 1}, {-1}, {2}} {
			if err := b.AcceptSelection(ev.ID, bad); err != ErrOffer {
				t.Fatal(err)
			}
		}
		err = b.AcceptSelection(ev.ID, []int{1})
		if !selectable {
			if err != ErrOffer {
				t.Fatal(err)
			}
			if err = b.Reject(ev.ID); err != nil {
				t.Fatal(err)
			}
			if err = <-result; err != ErrRejected {
				t.Fatal(err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = <-result; err != nil || !slices.Equal(names, []string{"folder/two"}) {
			t.Fatal(names, err)
		}
		for {
			select {
			case got := <-b.events:
				if got.Type == "progress" {
					continue
				}
				if got.Type != "received" || got.Total != 5 || got.Count != 1 {
					t.Fatal(got)
				}
				if _, err = os.Stat(filepath.Join(got.Path, "folder", "one")); !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(filepath.Join(got.Path, "folder", "two")); err != nil || string(data) != "hello" {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			break
		}
	}
}
func TestMalformedSelection(t *testing.T) {
	for _, h := range []string{"AA==", "BA==", "AQI=", "@@"} {
		m := message{Kind: "batch", selectable: true, Entries: manifest{{}, {}}}
		if err := m.readSelection(h); err != ErrProtocol {
			t.Fatal(h, err)
		}
	}
}
