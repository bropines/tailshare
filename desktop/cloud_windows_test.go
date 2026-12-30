//go:build windows && (amd64 || arm64)

package main

import (
	"context"
	"testing"
)

func TestCloudCancelOverlappingRead(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	key := cloudCookie.Add(1)
	req := &cloudRequest{transfer: 4, key: 7, start: 4096, length: 8192}
	s := &cloudSession{pending: map[*cloudRequest]context.CancelFunc{req: stop}}
	cloudSessions.Store(key, s)
	defer cloudSessions.Delete(key)
	info := &cloudInfo{Size: 152, Transfer: 4, Request: 7, User: key}
	p := &cloudFetch{Size: 32, Length: 4096}
	cloudCancelData(info, p)
	p.Offset = 8192
	info.Request = 8
	cloudCancelData(info, p)
	if ctx.Err() != nil {
		t.Fatal("unexpected cancellation")
	}
	info.Request = 7
	cloudCancelData(info, p)
	if ctx.Err() == nil {
		t.Fatal("expected cancellation")
	}
}
