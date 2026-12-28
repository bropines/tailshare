package main

import "testing"

func TestLocalizedMessageKeepsOriginalAndPayload(t *testing.T) {
	for _, tc := range []struct{ kind, raw, en string }{
		{"status", "Доставлено", "Delivered"},
		{"error", "Соединение закрыто", "Connection closed."},
		{"finished", "untrusted peer", "untrusted peer"},
		{"finished", "", ""},
	} {
		m := uiMsg{"type": tc.kind, "message": tc.raw, "value": "Доставлено", "request": "x"}
		localizeMessage(m)
		if m["message"] != tc.raw || m["messageEn"] != tc.en || m["value"] != "Доставлено" || m["request"] != "x" {
			t.Fatalf("%v", m)
		}
	}
	m := uiMsg{"type": "received", "value": "Отправка…"}
	localizeMessage(m)
	if len(m) != 2 {
		t.Fatal(m)
	}
}

func TestWebStatusKeys(t *testing.T) {
	w := &webSession{}
	for _, tc := range []struct{ kind, raw, key string }{
		{"ready", "", "connected"}, {"status", "Отправка…", "sending"}, {"status", "Доставлено", "delivered"},
		{"error", "private details", "failed"}, {"disconnected", "", "disconnected"},
	} {
		w.apply(webEvent{Type: tc.kind, Self: "self", Message: tc.raw})
		if w.state.Status != tc.key {
			t.Fatalf("%s: %q", tc.kind, w.state.Status)
		}
	}
}
