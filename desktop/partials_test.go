package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPartialCommands(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	n, api := testNetwork(t)
	home, err := configDir(n.profile)
	if err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(home, "inbox")
	if err = os.Mkdir(inbox, 0700); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 64)
	part := filepath.Join(inbox, "."+key+".pieces")
	legacy := filepath.Join(inbox, "."+key+".part")
	complete := filepath.Join(inbox, "finished.bin")
	for _, file := range []string{part, legacy, complete} {
		if err = os.WriteFile(file, []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m, _ := json.Marshal(uiMsg{"Key": key, "Name": "document", "Kind": "file", "Done": 3, "Total": 6, "Bits": "AQ=="})
	if err = os.WriteFile(part+".map", m, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var b bytes.Buffer
		err := inspectProfile(t.Context(), api, "partials", args, &b)
		return b.String(), err
	}
	guard, err := lockInbox(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run("--clear"); err == nil {
		t.Fatal("cleanup allowed during reception")
	}
	guard.Close()
	if got, err := run(); err != nil || !strings.Contains(got, "document") || strings.Contains(got, home) {
		t.Fatal(got, err)
	}
	for _, args := range [][]string{{"--discard", "../bad"}, {"--clear", "--discard", key}, {"--discard="}, {"--clear", "bad"}} {
		if _, err := run(args...); err == nil {
			t.Fatal(args)
		}
	}
	if _, err := run("--discard", key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got, err := run("--clear"); err != nil || !strings.Contains(got, `"bytes":3`) {
		t.Fatal(got, err)
	}
	if _, err := os.Stat(complete); err != nil {
		t.Fatal(err)
	}
}
