package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClipboardDIB(t *testing.T) {
	b := make([]byte, 48)
	b[0], b[4], b[8], b[12], b[14] = 40, 1, 2, 1, 24
	b[40], b[46] = 255, 255
	im, err := decodeDIB(b)
	if err != nil || im.NRGBAAt(0, 0).R != 255 || im.NRGBAAt(0, 1).B != 255 {
		t.Fatal("DIB not decoded", err)
	}
	if _, err = decodeDIB(b[:47]); err == nil {
		t.Fatal("short DIB accepted")
	}
	b[7] = 127
	if _, err = decodeDIB(b); err == nil {
		t.Fatal("huge DIB accepted")
	}
}

func TestAppPaths(t *testing.T) {
	for _, p := range []string{"cmd.exe", "C:/temp/file.cmd", "//host/share/file.exe", "C:/abc:stream.exe"} {
		if checkExecutable(p) == nil {
			t.Fatal("unsafe app path", p)
		}
	}
}

func TestExportMark(t *testing.T) {
	src := filepath.Join(t.TempDir(), "local")
	if err := os.WriteFile(src, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "new")
	if err := export(src, dst); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst + ":Zone.Identifier")
	if err != nil || !strings.Contains(string(data), "ZoneId=3") {
		t.Fatal("missing internet zone", err)
	}
}
