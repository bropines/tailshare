package main

import (
	"errors"
	"strings"
	"testing"
)

func TestDraftLimits(t *testing.T) {
	for _, tc := range []struct {
		kind, value string
		ok          bool
	}{
		{"text", "Здесь\n🌱", true}, {"link", "https://example.org/a", true}, {"link", "file:///notes", false}, {"link", "https://example.org/\n", false}, {"text", "\x00", false}, {"text", "\xff", false}, {"text", "\ufeffabc", false}, {"text", "  ", false}, {"file", "x", false}, {"text", strings.Repeat("<", 64<<10), true}, {"text", strings.Repeat("x", 65537), false},
	} {
		r, err := readDraft(tc.kind, strings.NewReader(tc.value))
		if (err == nil) != tc.ok || err != nil && !errors.Is(err, errSharedDraft) {
			t.Fatalf("unexpected result for %s %d", tc.kind, len(tc.value))
		}
		if tc.ok && (r.Draft.Value != tc.value || r.Draft.Kind != tc.kind) {
			t.Fatal("draft modified")
		}
	}
	r := &shareRequest{Draft: &sharedDraft{Kind: "text", Value: "note"}, Paths: []string{"C:\\a"}}
	if r.valid() {
		t.Fatal("mixed request accepted")
	}
	g := desktopWindow{sharedDraft: r.Draft}
	if g.stageSelection(&shareRequest{Paths: r.Paths}) {
		t.Fatal("overwrote a draft")
	}
}

func TestShareFilesStdin(t *testing.T) {
	r, err := readDraft("files", strings.NewReader(`["C:\\Trip","D:\\Фото 1.png"]`))
	if err != nil || len(r.Paths) != 2 || r.Paths[1] != `D:\Фото 1.png` {
		t.Fatal("file selection")
	}
	for _, input := range []string{"[]", "null", `["../../bad"]`, `["C:\\x"] []`, `{"cmd":"send"}`, strings.Repeat(" ", 513<<10)} {
		if _, err := readDraft("files", strings.NewReader(input)); err == nil {
			t.Fatal("accepted invalid file selection")
		}
	}
}
