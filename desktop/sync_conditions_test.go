package main

import "testing"

func TestSyncConditions(t *testing.T) {
	old := externalPower
	defer func() { externalPower = old }()
	externalPower = func() bool { return false }
	for _, cond := range []syncConditions{{ac: true}, {network: "not-a-network"}} {
		if _, stop, err := cond.watch(t.Context()); err == nil {
			stop()
			t.Fatal("failed open")
		}
	}
	externalPower = func() bool { return true }
	_, stop, err := (syncConditions{ac: true}).watch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stop()
}
