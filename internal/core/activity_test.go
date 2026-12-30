package core

import (
	"context"
	"testing"
)

func TestActivitySnapshot(t *testing.T) {
	e := &Engine{receiving: 2, pending: map[string]*offer{"new": {}, "already": {accepted: true}}}
	release, err := e.streamUploads.acquire(context.Background(), 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Activity(); got != (ActivityStats{ReceivingBlocks: 2, PendingOffers: 1, UploadStreams: 1}) {
		t.Fatal(got)
	}
	release()
	if e.Activity().UploadStreams != 0 {
		t.Fatal("released slot counted")
	}
}
