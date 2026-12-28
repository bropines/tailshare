package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bropines/tailshare"
)

func TestContentCLI(t *testing.T) {
	for _, tc := range []struct {
		cmd            string
		valid, invalid []string
	}{
		{"send", []string{"bundle -", "bundle - a album", "bundle parts.json", "--size 1 stream -", "--size 10737418240 --name track.wav stream -", "stream track.wav", "wifi -"},
			[]string{"bundle", "bundle - -", "bundle parts.json -", "stream -", "--size -1 stream -", "--size 0 stream -", "--size 1 stream movie.mp4", "--size 3 stream - extra", "--size 1 text -", "--size 1 --name ../file stream -", "wifi", "wifi - extra", "wifi config.json"}},
		{"receive", []string{"--kind wifi --stdout", "--kind stream --stdout", "--kind stream --stdout --max-bytes 2048"},
			[]string{"--kind stream", "--kind wifi", "--kind wifi --stdout --max-bytes 1", "--kind wifi --output test.json", "--kind stream --stdout --output video.mp4"}},
	} {
		args := []string{"--peer", "test-device"}
		if tc.cmd == "receive" {
			args = append(args, "--accept")
		}
		for _, line := range tc.valid {
			if _, err := parseCLI(tc.cmd, append(args, strings.Fields(line)...)); err != nil {
				t.Errorf("%s %s: %v", tc.cmd, line, err)
			}
		}
		for _, line := range tc.invalid {
			if _, err := parseCLI(tc.cmd, append(args, strings.Fields(line)...)); exitCode(err) != 2 {
				t.Errorf("%s accepted %s", tc.cmd, line)
			}
		}
	}
}

func TestBundleJSON(t *testing.T) {
	data := []byte(`[{"kind":"text","value":"hello 🌱"},{"kind":"link","value":"https://example.org/"}]`)
	path := filepath.Join(t.TempDir(), "parts.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"-", path} {
		in := bytes.NewReader(data)
		parts, err := readParts(src, in)
		if err != nil || len(parts) != 2 || parts[0].Value != "hello 🌱" || parts[1].Kind != "link" {
			t.Fatal(parts, err)
		}
		if (src == "-") != (in.Len() == 0) {
			t.Fatal("unexpected stdin consumption")
		}
		j, err := gatherBundle("phone", []string{path}, parts)
		if err != nil || len(j.inline) != 2 || len(j.parts) != 1 || j.parts[0].value != path {
			t.Fatal(err)
		}
		parts[0].Value = "changed"
		if j.inline[0].Value != "hello 🌱" {
			t.Fatal("bundle retained mutable parts")
		}
	}
	for _, raw := range []string{
		"null", "[]", "{}", string(data) + " []", string(data) + " trailing",
		`[{"kind":"text","value":"ok","path":"local.txt"}]`,
		`[{"kind":"file","value":"local.txt"}]`,
		`[{"kind":"link","value":"file:///local.txt"}]`,
		"[{\"kind\":\"text\",\"value\":\"\xff\"}]",
		string(data) + strings.Repeat(" ", 2<<20),
	} {
		if _, err := readParts("-", strings.NewReader(raw)); err == nil {
			t.Errorf("accepted malformed manifest (%d bytes)", len(raw))
		}
	}
}

func TestSyntheticOpenNetworkJSON(t *testing.T) {
	data := []byte(`{"ssid":"Synthetic Test","security":"open"}`)
	wifi, err := tailshare.ParseWiFi(data)
	if err != nil || wifi.Security != "open" || wifi.SSID != "Synthetic Test" {
		t.Fatal("open network rejected")
	}
	b, err := json.Marshal(wifi)
	if err != nil || !bytes.Equal(b, data) {
		t.Fatal("unexpected serialization")
	}
	for _, invalid := range []string{string(data) + "{}", `{"ssid":"Synthetic Test","security":"open","extra":true}`, `{"ssid":"Synthetic Test","security":"invalid"}`} {
		if _, err := tailshare.ParseWiFi([]byte(invalid)); err == nil || strings.Contains(err.Error(), "Synthetic Test") {
			t.Fatal("invalid configuration accepted or disclosed")
		}
	}
}
