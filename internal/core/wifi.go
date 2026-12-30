package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// WiFi is a personal network configuration. Never include it in progress,
// offer metadata, persistent history, crash diagnostics or automatic actions.
type WiFi struct {
	SSID     string `json:"ssid"`
	Security string `json:"security"`
	Password string `json:"password,omitempty"`
	Hidden   bool   `json:"hidden,omitempty"`
}

func (w WiFi) valid() bool {
	if len(w.SSID) == 0 || len(w.SSID) > 32 || !utf8.ValidString(w.SSID) || !utf8.ValidString(w.Password) || strings.IndexFunc(w.SSID, unicode.IsControl) >= 0 || strings.IndexFunc(w.Password, unicode.IsControl) >= 0 {
		return false
	}
	switch w.Security {
	case "open":
		return w.Password == ""
	case "WPA2", "WPA3":
		return len(w.Password) >= 8 && len(w.Password) <= 63
	}
	return false
}

// ParseWiFi reports no input data in error messages.
func ParseWiFi(data []byte) (WiFi, error) {
	var w WiFi
	if len(data) > 2048 || !utf8.Valid(data) {
		return WiFi{}, ErrProtocol
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return WiFi{}, ErrProtocol
	}
	fields := map[string]any{"ssid": &w.SSID, "security": &w.Security, "password": &w.Password, "hidden": &w.Hidden}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		dst := fields[key]
		if err != nil || !ok || dst == nil {
			return WiFi{}, ErrProtocol
		}
		delete(fields, key)
		var v json.RawMessage
		if d.Decode(&v) != nil || bytes.Equal(v, []byte("null")) || json.Unmarshal(v, dst) != nil {
			return WiFi{}, ErrProtocol
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return WiFi{}, ErrProtocol
	}
	if _, err := d.Token(); err != io.EOF || !w.valid() {
		return WiFi{}, ErrProtocol
	}
	return w, nil
}

// SendWiFi proposes only the data type. No SSID, digest or password is
// sent before consent. No fallback to ordinary text on unsupported clients.
func (e *Engine) SendWiFi(ctx context.Context, peer string, w WiFi) error {
	if !w.valid() {
		return ErrProtocol
	}
	ctx = e.bind(ctx, peer)
	id, err := newID()
	if err != nil {
		return err
	}
	m := message{ID: id, Kind: "wifi"}
	ctx = e.withUpload(ctx, peer, m)
	if err = e.exchange(ctx, peer, "POST", offers, &m, "accepted"); err != nil {
		return err
	}
	data, err := json.Marshal(w)
	if err != nil {
		return ErrProtocol
	}
	defer clear(data)
	return e.exchange(ctx, peer, "PUT", transfers+id, &message{Text: string(data)}, "delivered")
}
