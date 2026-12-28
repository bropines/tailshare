//go:build legacy_gui

package main

import (
	"slices"
	"testing"
)

func TestDraftNoOverwrite(t *testing.T) {
	r := &shareRequest{Draft: &sharedDraft{Kind: "text", Value: "note"}, Paths: []string{"C:\\a"}}
	g := desktopWindow{sharedDraft: r.Draft}
	if g.stageSelection(&shareRequest{Paths: r.Paths}) {
		t.Fatal("overwrote a draft")
	}
}

func TestExplorerIndependentSelections(t *testing.T) {
	g := desktopWindow{selection: []string{"C:\\first.txt"}, peer: "pinned"}
	if g.stageSelection(&shareRequest{Paths: []string{"C:\\second.txt"}}) || !slices.Equal(g.selection, []string{"C:\\first.txt"}) || g.peer != "pinned" {
		t.Fatal("unrelated selections mixed")
	}
}
