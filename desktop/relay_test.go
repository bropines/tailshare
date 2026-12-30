// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bropines/tailshare/relay/client"
)

func TestRelayKeys(t *testing.T) {
	dir := t.TempDir()
	cmd := uiCommand{Accepted: true, Value: "relay-keygen", Options: map[string]string{"folder": dir}}
	var out bytes.Buffer
	if err := executeRelay(t.Context(), cmd, &out); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "recipient.key")
	private, err := client.Private(path)
	if err != nil || !strings.HasPrefix(private, "AGE-SECRET-KEY-") {
		t.Fatal("missing private key")
	}
	if !strings.HasPrefix(out.String(), "age1") || strings.Contains(out.String(), private) {
		t.Fatal("expected public key only")
	}
	out.Reset()
	if executeRelay(t.Context(), cmd, &out) == nil || out.Len() != 0 {
		t.Fatal("allowed key overwrite")
	}
	if after, err := client.Private(path); err != nil || after != private {
		t.Fatal("key changed")
	}
}

func TestRelayRejectsInvalidDestination(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if _, err := client.Generate(token, false); err != nil {
		t.Fatal(err)
	}
	o := map[string]string{"folder": dir, "url": "https://localhost", "token": token, "limit": "5"}
	cmd := uiCommand{Accepted: true, Value: "relay-receive", Options: o}
	for _, name := range []string{"", ".", "..", "../file", "file:stream", "sub/file", "sub\\file"} {
		o["name"] = name
		var out bytes.Buffer
		if err := executeRelay(t.Context(), cmd, &out); err == nil || !strings.Contains(err.Error(), "filename") || out.Len() != 0 {
			t.Errorf("invalid filename %q", name)
		}
	}
}

func TestRelayReceiveRequiresDigest(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	key := filepath.Join(dir, "identity")
	if _, err := client.Generate(token, false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Generate(key, true); err != nil {
		t.Fatal(err)
	}
	o := map[string]string{"folder": dir, "url": "https://localhost", "token": token, "identity": key, "id": strings.Repeat("a", 32), "name": "out", "limit": "1"}
	cmd := uiCommand{Accepted: true, Value: "relay-receive", Options: o}
	var out bytes.Buffer
	if err := executeRelay(t.Context(), cmd, &out); err == nil || !strings.Contains(err.Error(), "SHA-256") || out.Len() != 0 {
		t.Errorf("missing SHA-256, got %v", err)
	}
}
