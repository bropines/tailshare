package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

func TestRecipientTargets(t *testing.T) {
	s := &guiSession{dir: "profile", fp: "self"}
	row := uiMsg{"name": "@Phone&\u202e%1\n", "trusted": true, "id": "peer", "fp": strings.Repeat("a", 64)}
	items := recipientRows(s, []uiMsg{row, {"trusted": false, "id": "untrusted", "fp": strings.Repeat("b", 64)}})
	if len(items) != 3 || strings.ContainsAny(items[0].Label, "@%\n\u202e") || !validPin(items[0].Target) || items[0].Target != row["target"] {
		t.Fatal(items)
	}
	for _, change := range []func(){func() { s.dir = "different" }, func() { s.fp = "different" }, func() { row["fp"] = strings.Repeat("b", 64) }, func() { row["id"] = "other" }} {
		old := row["target"]
		change()
		if recipientRows(s, []uiMsg{row})[0].Target == old {
			t.Fatal("stale target")
		}
	}
	if (&shareRequest{Paths: []string{os.Args[0]}, Target: "bad"}).valid() {
		t.Fatal("invalid target")
	}
}

func TestRecipientLifecycle(t *testing.T) {
	v := explorerVerb{fmt.Sprintf("Software\\TailShare-Menu-Test-%d-%d", os.Getpid(), time.Now().UnixNano()), os.Args[0]}
	if err := v.create(nil, nil); err != nil {
		t.Fatal(err)
	}
	defer v.remove()
	items := recipientRows(&guiSession{}, []uiMsg{{"trusted": true, "name": "Test Phone", "id": "p", "fp": strings.Repeat("a", 64)}})
	if changed, err := v.replaceMenu(items); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, err := v.replaceMenu(items); err != nil || changed {
		t.Fatal(changed, err)
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, v.child(0).key+"\\command", registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if k != 0 {
			k.Close()
		}
	}()
	cmd, _, err := k.GetStringValue("")
	if err != nil || cmd != v.commandTo(items[0].Target) || strings.Contains(cmd, "Phone") {
		t.Fatal(cmd, err)
	}
	if err = k.SetStringValue("", "custom"); err != nil {
		t.Fatal(err)
	}
	if err = v.remove(); err == nil {
		t.Fatal("removed customized menu")
	}
	if err = k.SetStringValue("", cmd); err != nil {
		t.Fatal(err)
	}
	k.Close()
	k = 0
	if changed, err := v.replaceMenu(recipientRows(nil, nil)); err != nil || !changed {
		t.Fatal(err)
	}
	if err = v.remove(); err != nil {
		t.Fatal(err)
	}
	if present, err := v.inspect(); present || err != nil {
		t.Fatal("not removed")
	}
}
