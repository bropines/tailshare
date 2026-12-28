package main

import "testing"

func TestNetworkIdentity(t *testing.T) {
	for i := 0; i < 3; i++ {
		ids := trustedCandidates()
		t.Log("Recognised network profiles", len(ids))
		for ip, id := range ids {
			if ip == "" || id == "" {
				t.Fatal("empty result")
			}
		}
	}
}
