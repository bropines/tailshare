//go:build legacy_gui

package main

import "testing"

func TestCoalescedGUIWake(t *testing.T) {
	g := &desktopWindow{callbacks: make(chan func(), 4)}
	var state string
	g.callbacks <- func() { state += "progress "; g.drainCallbacks() }
	g.callbacks <- func() { state += "received" }
	g.drainCallbacks()
	if state != "progress received" || len(g.callbacks) != 0 {
		t.Fatal(state)
	}
	g.closing = true
	g.callbacks <- func() { t.Fatal("callback after close") }
	g.drainCallbacks()
}
