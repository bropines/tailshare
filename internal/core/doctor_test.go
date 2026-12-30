package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestDoctor(t *testing.T) {
	r, _ := PresetBudget("eco")
	r.SetThermal(ThermalHot)
	a, _ := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) { c.Resources = r })
	report, err := a.Doctor(t.Context(), "peer", 3)
	if err != nil || report.Transport == "" || report.Samples != 3 || report.MedianMicros > report.P95Micros || !report.Peer.Known || report.Hint != "thermal" {
		t.Fatal(report, err)
	}
	raw, _ := json.Marshal(report)
	for _, secret := range []string{"peer", a.cfg.Pin("peer"), "127.0.0.1"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("sensitive output")
		}
	}
	if _, err = a.Doctor(t.Context(), "peer", 11); err != ErrProtocol {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if report, err = a.Doctor(ctx, "peer", 2); err == nil || report.Samples != 0 {
		t.Fatal(report, err)
	}
}
