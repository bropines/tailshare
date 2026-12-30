package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"tailscale.com/client/local"
)

var browserOrigin = regexp.MustCompile(`^chrome-extension://[a-p]{32}/$`)
var browserPeer = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func isBrowserLaunch(args []string) bool {
	if len(args) == 2 && strings.HasPrefix(args[1], "--parent-window=") {
		args = args[:1]
	}
	return len(args) == 1 && browserOrigin.MatchString(args[0]) ||
		len(args) == 2 && filepath.IsAbs(args[0]) && strings.HasSuffix(args[0], ".json") && args[1] == "tailshare@bropines.github.io"
}

type browserRequest struct {
	Peer      string `json:"peer"`
	Kind      string `json:"kind"`
	Value     string `json:"value"`
	Confirmed bool   `json:"confirmed"`
}

func (r browserRequest) valid() bool {
	if !r.Confirmed || !browserPeer.MatchString(r.Peer) || validateText(r.Value) != nil || strings.TrimSpace(r.Value) == "" {
		return false
	}
	if r.Kind == "text" {
		return true
	}
	if r.Kind != "link" || len(r.Value) > 16<<10 || strings.ContainsAny(r.Value, "\\\r\n\t ") {
		return false
	}
	u, err := url.Parse(r.Value)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}

// sendNativeMessage starts a separate process for each confirmed request.
// The browser enforces the extension allowlist in the registered manifest.
func runBrowser(ctx context.Context, args []string) error {
	if len(args) > 0 && !isBrowserLaunch(args) {
		return errUsage
	}
	return browserMessage(os.Stdin, os.Stdout, func(r browserRequest) error {
		return oneShot(ctx, &local.Client{}, "send", []string{"--peer", r.Peer, "--timeout", "2m", r.Kind, "-"}, strings.NewReader(r.Value), io.Discard, io.Discard)
	})
}

func browserMessage(in io.Reader, out io.Writer, send func(browserRequest) error) error {
	var size uint32
	if err := binary.Read(in, binary.NativeEndian, &size); err != nil {
		return err
	}
	if size == 0 || size > 400<<10 {
		return errUsage
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(in, data); err != nil {
		return err
	}
	var req browserRequest
	status := "invalid"
	if utf8.Valid(data) && json.Unmarshal(data, &req) == nil && req.valid() {
		status = map[int]string{0: "sent", 3: "untrusted", 4: "rejected", 5: "timeout"}[exitCode(send(req))]
		if status == "" {
			status = "failed"
		}
	}
	reply, _ := json.Marshal(map[string]string{"status": status})
	if err := binary.Write(out, binary.NativeEndian, uint32(len(reply))); err != nil {
		return err
	}
	_, err := out.Write(reply)
	return err
}
