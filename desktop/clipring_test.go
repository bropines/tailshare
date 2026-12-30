package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestClipRingHistory(t *testing.T) {
	var ring clipRing
	for i := 0; i < 11; i++ {
		if err := ring.add(fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if ring[9] != "1" || ring[0] != "10" {
		t.Fatal(ring)
	}
	ring.add("5")
	if ring[0] != "5" || ring[1] != "10" || ring[6] != "4" || ring[9] != "1" {
		t.Fatal(ring)
	}
	for _, s := range []string{"", "x\x00", "\xff", strings.Repeat("x", 65537)} {
		if ring.add(s) == nil {
			t.Fatal("invalid capture")
		}
	}
	if ring[0] != "5" {
		t.Fatal(ring)
	}
}

func TestClipRingReview(t *testing.T) {
	for _, v := range []string{"https://test.invalid", "http://test.invalid/a?b=1"} {
		if clipKind(v) != "link" {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"https://u@test.invalid", "file:///tmp/x", "steam://run/3", "javascript:alert(1)", "https://test.invalid/%00", "https://test.invalid\n"} {
		if clipKind(v) != "text" {
			t.Fatal(v)
		}
		if reviewClip(t.Context(), "open", "peer", v, io.Discard, nil, nil, nil) == nil {
			t.Fatal(v)
		}
	}
	for _, action := range []string{"paste", "open"} {
		value := "https://test.invalid"
		if action == "paste" {
			value = "a\x1b[2J\n\u202eb"
		}
		for _, choice := range []string{"yes", "", "cancel", "approve"} {
			ctx, cancel := context.WithCancel(t.Context())
			var out strings.Builder
			called := 0
			read := func() (string, error) {
				if strings.ContainsAny(out.String(), "\x1b\u202e") {
					t.Fatal("control sequence leaked")
				}
				if choice == "cancel" {
					cancel()
				} else if choice != "approve" {
					return choice, nil
				}
				_, s, _ := strings.Cut(out.String(), "Type ")
				return strings.Fields(s)[0], nil
			}
			apply := func(op string) func(string) error {
				return func(v string) error {
					if op != action || v != value {
						t.Fatal(op, v)
					}
					called++
					return nil
				}
			}
			err := reviewClip(ctx, action, "peer", value, &out, read, apply("paste"), apply("open"))
			cancel()
			if choice == "approve" {
				if err != nil || called != 1 {
					t.Fatal(choice, err, called)
				}
			} else if err == nil || called != 0 {
				t.Fatal(choice, err, called)
			}
		}
	}
}
