package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
)

func TestNativeUI(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	_, api := testNetwork(t)
	pin := strings.Repeat("3a", 32)
	var input, output bytes.Buffer
	enc := json.NewEncoder(&input)
	for _, cmd := range []uiCommand{
		{Cmd: "text", ID: "phone", Value: "private"},
		{Cmd: "connect"},
		{Cmd: "decode", Value: "tailshare://pair?v=1&id=phone&fp=" + pin},
		{Cmd: "text", ID: "phone", FP: pin, Value: "private"},
		{Cmd: "pin", ID: "phone", FP: pin},
		{Cmd: "text", ID: "phone", FP: strings.Repeat("1", 64), Value: "private"},
		{Cmd: "unpin", ID: "phone"},
		{Cmd: "quit"},
	} {
		if err := enc.Encode(cmd); err != nil {
			t.Fatal(err)
		}
	}
	listen := func(_, addr string) (net.Listener, error) {
		if addr != "100.64.0.10:28116" {
			t.Fatal(addr)
		}
		return net.Listen("tcp4", "127.0.0.1:0")
	}
	if err := serveUI(context.Background(), api, &input, &output, listen); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "private") {
		t.Fatal("echoed payload")
	}
	dec := json.NewDecoder(&output)
	for _, want := range []string{"interfaces", "error", "ready", "peers", "pair", "error", "peers", "error", "disconnected", "ready", "peers"} {
		var got uiMsg
		if err := dec.Decode(&got); err != nil || got["type"] != want {
			t.Fatal(want, got["type"], got["message"], err)
		}
		if want == "pair" && got["fp"] != pin {
			t.Fatal(got)
		}
		if want == "ready" && (got["self"] != "self" || got["qr"] == "") {
			t.Fatal("missing identity")
		}
	}
}

type closingUI struct{ peers bool }

func (w *closingUI) Write(b []byte) (int, error) {
	if w.peers {
		return 0, io.ErrClosedPipe
	}
	w.peers = bytes.Contains(b, []byte(`"type":"peers"`))
	return len(b), nil
}

func TestHostedExitAfterPeers(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME", "APPDATA"} {
		t.Setenv(key, dir)
	}
	_, api := testNetwork(t)
	listen := func(_, _ string) (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }
	out := new(closingUI)
	if err := serveHostedUI(t.Context(), api, strings.NewReader(`{"cmd":"connect"}`), out, listen, make(chan shellPreview)); err != nil || !out.peers {
		t.Fatal(err, out.peers)
	}
}
