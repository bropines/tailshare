package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestConsent(t *testing.T) {
	for _, answer := range []string{"y\n", "n\n", "y extra\n", ""} {
		var out bytes.Buffer
		if err := demo(strings.NewReader(answer), &out); err != nil {
			t.Fatal(err)
		}
		accepted := answer == "y\n"
		if strings.Contains(out.String(), "Hello from TailShare!") != accepted || strings.Contains(out.String(), "Declined.") == accepted {
			t.Fatal(out.String())
		}
	}
}
