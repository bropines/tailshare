package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMutualPin(t *testing.T) {
	a, err := identity()
	if err != nil {
		t.Fatal(err)
	}
	b, err := identity()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"ok", "wrong-sender", "wrong-recipient"} {
		t.Run(test, func(t *testing.T) {
			aPin, bPin := digest(a.Certificate[0]), digest(b.Certificate[0])
			if test == "wrong-sender" {
				aPin = bPin
			}
			if test == "wrong-recipient" {
				bPin = aPin
			}
			client, err := pinned(a, bPin, false)
			if err != nil {
				t.Fatal(err)
			}
			server, err := pinned(b, aPin, true)
			if err != nil {
				t.Fatal(err)
			}
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			received := make(chan struct{}, 1)
			s := http.Server{Handler: receiver(server, received)}
			defer s.Close()
			go s.Serve(tls.NewListener(l, server))
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err = send(ctx, l.Addr().String(), client)
			if (err == nil) != (test == "ok") || (len(received) == 1) != (test == "ok") {
				t.Fatalf("send: %v received=%d", err, len(received))
			}
		})
	}
}

func TestRejectOtherPreview(t *testing.T) {
	req := httptest.NewRequest("POST", prefix+"prepare-upload", strings.NewReader(`{"files":{"x":{"id":"x","fileType":"text/plain","preview":"other","size":5}}}`))
	w := httptest.NewRecorder()
	receiver(nil, nil).ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("status: %d", w.Code)
	}
}
