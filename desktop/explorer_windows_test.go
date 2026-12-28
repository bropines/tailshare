package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSendToLifecycle(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "проба & 'x' (demo).exe")
	if err := os.WriteFile(exe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "TailShare.lnk")
	for _, action := range []string{"status", "install", "install", "status", "remove", "remove"} {
		if action == "remove" {
			if _, err := os.Stat(path); err == nil {
				if _, err := sendToLink("remove", filepath.Join(dir, "other.exe"), path); err == nil {
					t.Fatal("removed unrelated shortcut")
				}
			}
		}
		present, err := sendToLink(action, exe, path)
		if err != nil {
			t.Fatal(action, err)
		}
		_, err = os.Stat(path)
		if present != (err == nil) || action == "install" && !present || action == "remove" && present {
			t.Fatal("incorrect state", action)
		}
	}
	v := explorerVerb{exe: exe}
	if v.command() != "\""+exe+"\" share -- \"%1\"" || v.values()["MultiSelectModel"] != "Single" {
		t.Fatal("unsafe command")
	}
	if configureExplorer("enable") != errUsage {
		t.Fatal("unexpected shell action")
	}
}
