package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHostedBrowserLifecycle(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME", "APPDATA"} {
		t.Setenv(key, dir)
	}
	_, api := testNetwork(t)
	old := hostBrowse
	defer func() { hostBrowse = old }()
	var previous string
	var opens int
	client := http.Client{Timeout: 2 * time.Second}
	hostBrowse = func(address string) error {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() != "127.0.0.1" || u.Fragment == "" || address == previous {
			t.Error("wrong browser endpoint")
			return errUsage
		}
		if previous != "" {
			if resp, err := client.Get(previous); err == nil {
				resp.Body.Close()
				t.Error("previous listener still reachable")
			}
		}
		previous = address
		opens++
		req, _ := http.NewRequest("POST", address, strings.NewReader(`{"Cmd":"state"}`))
		req.URL.Path = "/api"
		req.Header.Set("Authorization", "Bearer "+u.Fragment)
		req.Header.Set("Origin", "http://"+u.Host)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Error("state unavailable")
			return errUsage
		}
		defer resp.Body.Close()
		var state struct {
			Hosted bool
			Self   string
		}
		if json.NewDecoder(resp.Body).Decode(&state) != nil || !state.Hosted || state.Self != "self" {
			t.Error("wrong hosted identity")
		}
		return nil
	}
	input := strings.NewReader(`{"cmd":"connect"}
{"cmd":"web-open"}
{"cmd":"web-stop"}
{"cmd":"web-open"}
{"cmd":"connect"}
{"cmd":"web-open"}
{"cmd":"quit"}`)
	listen := func(_, _ string) (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }
	if err := serveHostedUI(context.Background(), api, input, io.Discard, listen, make(chan shellPreview)); err != nil || opens != 3 {
		t.Fatal(err, opens)
	}
	if resp, err := client.Get(previous); err == nil {
		resp.Body.Close()
		t.Fatal("web listener survived quit")
	}
}
