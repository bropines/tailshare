package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrowserLaunch(t *testing.T) {
	origin := "chrome-extension://" + strings.Repeat("a", 32) + "/"
	if !isBrowserLaunch([]string{origin}) || !isBrowserLaunch([]string{origin, "--parent-window=0"}) || !isBrowserLaunch([]string{filepath.Join(t.TempDir(), "host.json"), "tailshare@bropines.github.io"}) || isBrowserLaunch([]string{"https://example.org/"}) || isBrowserLaunch(nil) {
		t.Fatal("unexpected browser launch detection")
	}
}

func TestBrowserMessage(t *testing.T) {
	for _, tc := range []struct {
		kind, value      string
		confirmed, valid bool
	}{
		{"text", "Привет\n🙂", true, true}, {"link", "https://example.org/a?b=c", true, true},
		{"text", "secret", false, false}, {"file", "/tmp/x", true, false}, {"text", strings.Repeat("x", 65537), true, false},
		{"link", "https://user:pass@example.org", true, false}, {"link", "javascript:alert(1)", true, false},
	} {
		req := browserRequest{"n123", tc.kind, tc.value, tc.confirmed}
		data, _ := json.Marshal(req)
		var in, out bytes.Buffer
		binary.Write(&in, binary.NativeEndian, uint32(len(data)))
		in.Write(data)
		sent := false
		err := browserMessage(&in, &out, func(got browserRequest) error {
			sent = true
			if got != req {
				t.Fatal("request changed")
			}
			return errors.New("sensitive details")
		})
		want := `{"status":"invalid"}`
		if tc.valid {
			want = `{"status":"failed"}`
		}
		var n uint32
		if err != nil || sent != tc.valid || binary.Read(&out, binary.NativeEndian, &n) != nil || int(n) != out.Len() || out.String() != want {
			t.Fatalf("%v %v %q", err, sent, out.String())
		}
	}
	for _, n := range []uint32{0, 32, 1 << 30} {
		var in bytes.Buffer
		binary.Write(&in, binary.NativeEndian, n)
		if browserMessage(&in, io.Discard, nil) == nil {
			t.Fatal("bad frame accepted")
		}
	}
}
