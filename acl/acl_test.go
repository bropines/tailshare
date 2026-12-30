package acl

import (
	"github.com/bropines/tailshare"
	"strings"
	"testing"
)

func TestAllow(t *testing.T) {
	pin := strings.Repeat("a", 64)
	p, err := Parse([]byte(`{"version":1,"default":"deny","devices":{"a":{"receive":["file"],"send":["text"],"drive":{"Photos":"read"},"maxBytes":5,"pin":"` + pin + `"},"b":{"readDrive":true}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, kind, name string
		out            bool
		size           int64
		want           bool
	}{
		{"a", "file", "", false, 5, true}, {"a", "file", "", false, 6, false}, {"a", "text", "", true, 1, true}, {"a", "file", "", true, 0, false},
		{"a", "drive-publish", "Photos", true, -1, true}, {"a", "drive-publish", "Private", true, -1, false}, {"a", "drive-publish", "", true, -1, false},
		{"a", "drive", "catalog", false, -1, false}, {"b", "drive", "catalog", false, -1, true}, {"b", "drive", "catalog", true, -1, false}, {"c", "text", "", false, 1, false},
	} {
		r := tailshare.AccessRequest{PeerID: c.id, Pin: pin, Kind: c.kind, Name: c.name, Outgoing: c.out, Size: c.size}
		if p.Allow(r) != c.want {
			t.Error(c)
		}
		if c.id == "a" {
			r.Pin = strings.Repeat("b", 64)
			if p.Allow(r) {
				t.Fatal("changed key")
			}
		}
	}
}
func TestInvalid(t *testing.T) {
	for _, s := range []string{"", "{}", strings.Repeat("a", MaxSize+1), `{"version":1,"default":"ask","devices":null}`, `{"version":1,"default":"deny","default":"ask","devices":{}}`, `{"version":1,"default":"ask","devices":{}}{}`, `{"version":1,"default":"ask","devices":{"a":{},"\u0061":{}}}`} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("accepted %.80q", s)
		}
	}
	for _, part := range []string{`"send":["*"]`, `"drive":{"..":"read"}`, `"drive":{"a":"write"}`, `"Send":[]`, `"readDrive":1`, `"receive":["text","text"]`, `"maxBytes":0`, `"pin":"abc"`, `"pin":""`, `"maxBytes":null`, `"clipboard":true`} {
		if _, err := Parse([]byte(`{"version":1,"default":"ask","devices":{"a":{` + part + `}}}`)); err == nil {
			t.Error(part)
		}
	}
}

func TestDriveWriteACL(t *testing.T) {
	p, err := Parse([]byte(`{"version":1,"default":"ask","devices":{"a":{"maxBytes":5,"drive":{"*":"read"},"writeDrive":{"Docs":"receive","Send":"send","Both":"both"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, name string
		out      bool
		size     int64
		want     bool
	}{
		{"a", "Docs", false, 5, true}, {"a", "Docs", true, 5, false}, {"a", "Other", false, 1, false}, {"unknown", "Docs", false, 1, false}, {"a", "Both", true, 6, false}, {"a", "Both", true, 4, true}, {"a", "Send", true, 5, true}, {"a", "Send", false, 5, false},
	} {
		if got := p.Allow(tailshare.AccessRequest{Kind: "drive-write", Name: c.name, PeerID: c.id, Pin: strings.Repeat("f", 64), Size: c.size, Outgoing: c.out}); got != c.want {
			t.Fatal(c)
		}
	}
	for _, raw := range []string{`{"*":"both"}`, `{"Docs":"read"}`, `{"Docs":"both","Docs":"send"}`, `{"../etc":"send"}`} {
		if _, err := Parse([]byte(`{"version":1,"default":"deny","devices":{"p":{"writeDrive":` + raw + `}}}`)); err == nil {
			t.Fatal(raw)
		}
	}
}
