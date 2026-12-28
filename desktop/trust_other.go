//go:build !windows

package main

// No persistent network identity on these hosts. Consent is session-only.
func trustedCandidates() map[string]string { return nil }

const persistentAuto = false
