package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNearbyBluetooth(t *testing.T) {
	scan := func(_ context.Context, script string, d time.Duration) ([]byte, error) {
		if script == "info 22:33:44:55:66:77\n" {
			return []byte("  UUID: Vendor specific (" + nearbyUUID + ")"), nil
		}
		if !strings.Contains(script, "uuids "+nearbyUUID) || d != 8*time.Second {
			t.Fatal(script, d)
		}
		return []byte("Device 00:11:22:33:44:55 cached\n\x1b[K[\x1b[0;92mNEW\x1b[0m] Device 11:22:33:44:55:66 phone\x07\n[CHG] Device 11:22:33:44:55:66 UUIDs: " + nearbyUUID + "\n[CHG] Device 11:22:33:44:55:66 UUIDs: " + nearbyUUID + "\n[CHG] Device 22:33:44:55:66:77 RSSI: -70\n[CHG] Device 33:44:55:66:77:88 UUIDs: 1234\n"), nil
	}
	var out strings.Builder
	if err := nearbyCommand(context.Background(), []string{"bluetooth"}, &out, scan, nil, nil); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if strings.ContainsAny(s, "\x07\x1b") || strings.Contains(s, "cached") || strings.Contains(s, "77:88") || strings.Count(s, "11:22:33:44:55:66") != 1 || !strings.Contains(s, "phone") || !strings.Contains(s, "22:33:44:55:66:77") {
		t.Fatal(s)
	}
}

func TestNearbyUSBExplicit(t *testing.T) {
	var out strings.Builder
	var opened []string
	run := func(args ...string) error {
		return nearbyCommand(context.Background(), args, &out, nil, func(context.Context) (map[string]string, error) {
			return map[string]string{"192.168.42.2": "usb0"}, nil
		}, func(ip string) error { opened = append(opened, ip); return nil })
	}
	if err := run("usb"); err != nil || !strings.Contains(out.String(), "192.168.42.2") {
		t.Fatal(out.String(), err)
	}
	if run("usb", "192.168.42.1") == nil || run("usb", "192.168.42.2", "extra") == nil || len(opened) != 0 {
		t.Fatal(opened)
	}
	if err := run("usb", "192.168.42.2"); err != nil || len(opened) != 1 || opened[0] != "192.168.42.2" {
		t.Fatal(opened, err)
	}
}

func TestNearbyAdvertise(t *testing.T) {
	session := func(_ context.Context, script string, d time.Duration) ([]byte, error) {
		if !strings.Contains(script, "uuids "+nearbyUUID+"\ntimeout 30\nback\nadvertise broadcast\n") || d != 30*time.Second {
			t.Fatal(script, d)
		}
		return []byte("Advertising object registered"), nil
	}
	var out strings.Builder
	if err := nearbyCommand(context.Background(), []string{"advertise"}, &out, session, nil, nil); err != nil {
		t.Fatal(err)
	}
}
