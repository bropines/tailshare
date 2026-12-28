package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// A menu entry is a snapshot, never authorization. Only an exact match
// against the current profile, peer and pinned key can select a recipient.
type recipient struct{ Label, Target string }

func recipientRows(s *guiSession, rows []uiMsg) []recipient {
	var items []recipient
	for _, row := range rows {
		id, _ := row["id"].(string)
		fp, _ := row["fp"].(string)
		if row["trusted"] != true || id == "" || !validPin(fp) {
			continue
		}
		token := fmt.Sprintf("%x", sha256.Sum256([]byte(s.dir+"\x00"+s.fp+"\x00"+id+"\x00"+fp)))
		row["target"] = token
		if len(items) >= 14 {
			continue
		}
		name, _ := row["name"].(string)
		name = strings.Join(strings.Fields(cleanLabel(name)), " ")
		if name == "" {
			name = "TailShare"
		}
		chars := []rune(name)
		if len(chars) > 40 {
			name = string(chars[:39]) + "…"
		}
		// Prevent indirect resource loading and menu accelerator injection.
		label := strings.NewReplacer("&", "&&", "@", "＠", "%", "％").Replace(name) + " · " + fp[:6]
		items = append(items, recipient{label, token})
	}
	choose, pair := "Choose a recipient…", "Pair a device…"
	if windowsRussian() {
		choose, pair = "Выбрать получателя…", "Сопрячь устройство…"
	}
	return append(items, recipient{Label: choose}, recipient{Label: pair, Target: "pair"})
}

func (v explorerVerb) child(i int) explorerVerb {
	return explorerVerb{fmt.Sprintf("%s\\shell\\item%02d", v.key, i), v.exe}
}
func (v explorerVerb) commandTo(target string) string {
	if target == "" {
		return v.command()
	}
	return fmt.Sprintf("\"%s\" share --target %s -- \"%%1\"", v.exe, target)
}

func (v explorerVerb) readCascade(k registry.Key) ([]recipient, error) {
	data, kind, err := k.GetStringValue("TailShareItems")
	if err != nil || kind != registry.SZ || len(data) > 32768 {
		return nil, errVerbConflict
	}
	var items []recipient
	if json.Unmarshal([]byte(data), &items) != nil || len(items) < 2 || len(items) > 16 {
		return nil, errVerbConflict
	}
	if s, kind, err := k.GetStringValue("SubCommands"); err != nil || kind != registry.SZ || s != "" {
		return nil, errVerbConflict
	}
	shell, err := registry.OpenKey(k, "shell", registry.READ)
	if err != nil {
		return nil, errVerbConflict
	}
	defer shell.Close()
	if st, err := shell.Stat(); err != nil || st.ValueCount != 0 || st.SubKeyCount != uint32(len(items)) {
		return nil, errVerbConflict
	}
	for i, item := range items {
		if (i == len(items)-1 && item.Target != "pair") || (i == len(items)-2 && item.Target != "") || (i < len(items)-2 && !validPin(item.Target)) || item.Label == "" {
			return nil, errVerbConflict
		}
		child := v.child(i)
		if ok, _, err := child.inspectEntry(&item); err != nil || !ok {
			return nil, errVerbConflict
		}
	}
	return items, nil
}

func (v explorerVerb) replaceMenu(items []recipient) (bool, error) {
	ok, old, err := v.inspectEntry(nil)
	if err != nil || !ok || slices.Equal(old, items) {
		return false, err
	}
	if err = v.remove(); err != nil {
		return false, err
	}
	if err = v.create(nil, items); err != nil {
		return false, errors.Join(err, v.create(nil, old))
	}
	return true, nil
}

func syncRecipients(s *guiSession, rows []uiMsg) {
	if portablePath != "" || portableErr != nil {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	items := recipientRows(s, rows)
	changed := false
	for _, v := range explorerVerbs(exe) {
		if updated, _ := v.replaceMenu(items); updated {
			changed = true
		}
	}
	if changed {
		windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify").Call(0x08000000, 0, 0, 0)
	}
}

func init() { hostRecipients = syncRecipients }
