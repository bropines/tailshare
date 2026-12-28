package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func init() { shellIntegration = configureExplorer }

// Explorer supplies selected paths as arguments to the EXE directly. No
// shell interpreter or PowerShell is involved when using either menu.
const sendToScript = `
$ErrorActionPreference = 'Stop'
$ws = New-Object -ComObject WScript.Shell
$path = $env:TAILSHARE_SHORTCUT
$exe = $env:TAILSHARE_PROGRAM
$exists = [IO.File]::Exists($path)
if ($exists) {
  $link = $ws.CreateShortcut($path)
  if ($link.TargetPath -ne $exe -or $link.Arguments -cne 'share --' -or
      $link.WorkingDirectory -ne [IO.Path]::GetDirectoryName($exe) -or
      $link.WindowStyle -ne 1 -or $link.Hotkey -notin @('', 'None') -or
      $link.IconLocation -notin @('', ',0', ', 0') -or
      $link.Description -cne 'TailShare Explorer v1') { throw 'Existing shortcut belongs to another installation' }
}
if ($env:TAILSHARE_ACTION -eq 'install' -and !$exists) {
  $tmp = [IO.Path]::Combine([IO.Path]::GetDirectoryName($path), ([guid]::NewGuid().ToString() + '.lnk'))
  try {
    $link = $ws.CreateShortcut($tmp)
    $link.TargetPath = $exe
    $link.Arguments = 'share --'
    $link.Description = 'TailShare Explorer v1'
    $link.WorkingDirectory = [IO.Path]::GetDirectoryName($exe)
    $link.Save()
    [IO.File]::Move($tmp,$path)
  } finally { if ([IO.File]::Exists($tmp)) { [IO.File]::Delete($tmp) } }
  $exists = $true
}
if ($env:TAILSHARE_ACTION -eq 'remove' -and $exists) {
  [IO.File]::Delete($path)
  $exists = $false
}
[Console]::Write($exists)
`

func sendToLink(action, exe, path string) (bool, error) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(sys, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", sendToScript)
	cmd.Dir = sys
	cmd.Env = append(os.Environ(), "TAILSHARE_ACTION="+action, "TAILSHARE_PROGRAM="+exe, "TAILSHARE_SHORTCUT="+path)
	out, err := cmd.Output()
	if err != nil || string(out) != "True" && string(out) != "False" {
		return false, errors.New("cannot manage SendTo shortcut, check PowerShell availability and existing TailShare.lnk")
	}
	return string(out) == "True", nil
}

type explorerVerb struct{ key, exe string }

func (v explorerVerb) values() map[string]string {
	return map[string]string{
		"MUIVerb":          explorerLabel(),
		"Icon":             fmt.Sprintf("\"%s\",0", v.exe),
		"MultiSelectModel": "Single",
		"TailShareOwner":   v.exe,
	}
}
func (v explorerVerb) command() string { return fmt.Sprintf("\"%s\" share -- \"%%1\"", v.exe) }

var errVerbConflict = errors.New("Explorer command already exists or was modified, refusing to replace it")

// Never delete a parent key, another installation or a customized verb.
func (v explorerVerb) inspect() (bool, error) {
	ok, _, err := v.inspectEntry(nil)
	return ok, err
}

func (v explorerVerb) inspectEntry(item *recipient) (bool, []recipient, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, v.key, registry.READ)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	defer k.Close()
	fields := v.values()
	var target string
	if item != nil {
		fields["MUIVerb"] = item.Label
		target = item.Target
	}
	st, err := k.Stat()
	cascade := err == nil && item == nil && st.ValueCount == uint32(len(fields)+2)
	if err != nil || (!cascade && st.ValueCount != uint32(len(fields))) || st.SubKeyCount != 1 {
		return false, nil, errVerbConflict
	}
	for name, want := range fields {
		got, typ, err := k.GetStringValue(name)
		// An existing registration can predate a language switch.
		knownLabel := item == nil && name == "MUIVerb" && (got == explorerRU || got == explorerEN)
		if err != nil || typ != registry.SZ || (got != want && !knownLabel) {
			return false, nil, errVerbConflict
		}
	}
	if cascade {
		items, err := v.readCascade(k)
		return err == nil, items, err
	}
	c, err := registry.OpenKey(k, "command", registry.READ)
	if err != nil {
		return false, nil, errVerbConflict
	}
	defer c.Close()
	st, err = c.Stat()
	if err != nil || st.ValueCount != 1 || st.SubKeyCount != 0 {
		return false, nil, errVerbConflict
	}
	got, typ, err := c.GetStringValue("")
	if err != nil || typ != registry.SZ || got != v.commandTo(target) {
		return false, nil, errVerbConflict
	}
	return true, nil, nil
}
func (v explorerVerb) install() error { return v.create(nil, recipientRows(nil, nil)) }
func (v explorerVerb) create(item *recipient, items []recipient) (err error) {
	k, exists, err := registry.CreateKey(registry.CURRENT_USER, v.key, registry.WRITE)
	if err != nil {
		return err
	}
	defer k.Close()
	if exists {
		return errVerbConflict
	}
	defer func() {
		if err != nil {
			_ = registry.DeleteKey(registry.CURRENT_USER, v.key)
		}
	}()
	fields := v.values()
	var target string
	if item != nil {
		fields["MUIVerb"] = item.Label
		target = item.Target
	}
	if len(items) > 0 {
		data, err := json.Marshal(items)
		if err != nil {
			return err
		}
		fields["TailShareItems"] = string(data)
		fields["SubCommands"] = ""
	}
	for name, value := range fields {
		if err = k.SetStringValue(name, value); err != nil {
			return err
		}
	}
	if len(items) > 0 {
		shell, exists, e := registry.CreateKey(k, "shell", registry.WRITE)
		if e != nil {
			return e
		}
		shell.Close()
		if exists {
			return errVerbConflict
		}
		for i, r := range items {
			if e = v.child(i).create(&r, nil); e != nil {
				for j := 0; j < i; j++ {
					_ = v.child(j).removeEntry(&items[j])
				}
				_ = registry.DeleteKey(k, "shell")
				return e
			}
		}
		return nil
	}
	c, exists, err := registry.CreateKey(k, "command", registry.WRITE)
	if err != nil {
		return err
	}
	defer c.Close()
	if exists {
		return errVerbConflict
	}
	if err = c.SetStringValue("", v.commandTo(target)); err != nil {
		_ = registry.DeleteKey(k, "command")
	}
	return err
}
func (v explorerVerb) remove() error {
	return v.removeEntry(nil)
}
func (v explorerVerb) removeEntry(item *recipient) error {
	ok, items, err := v.inspectEntry(item)
	if err != nil || !ok {
		return err
	}
	if len(items) > 0 {
		for i, r := range items {
			if err := v.child(i).removeEntry(&r); err != nil {
				return err
			}
		}
		if err := registry.DeleteKey(registry.CURRENT_USER, v.key+"\\shell"); err != nil {
			return err
		}
	} else if err = registry.DeleteKey(registry.CURRENT_USER, v.key+"\\command"); err != nil {
		return err
	}
	return registry.DeleteKey(registry.CURRENT_USER, v.key)
}
func explorerVerbs(exe string) []explorerVerb {
	return []explorerVerb{{"Software\\Classes\\*\\shell\\TailShare.Share", exe}, {"Software\\Classes\\Directory\\shell\\TailShare.Share", exe}}
}
func configureExplorer(action string) error {
	if action != "install" && action != "remove" && action != "status" {
		return errUsage
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.ContainsAny(exe, "%\"") || localSelection([]string{exe}) != nil {
		return errors.New("run from a permanent local path without percent signs or junctions")
	}
	dir, err := windows.KnownFolderPath(windows.FOLDERID_SendTo, 0)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "TailShare.lnk")
	if localSelection([]string{dir}) != nil {
		return errSharePath
	}
	if _, err := os.Lstat(path); err == nil {
		if localSelection([]string{path}) != nil {
			return errSharePath
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	verbs := explorerVerbs(exe)
	present := make([]bool, len(verbs))
	for i, v := range verbs {
		if present[i], err = v.inspect(); err != nil {
			return err
		}
	}
	link, err := sendToLink("status", exe, path)
	if err != nil {
		return err
	}
	if action != "status" {
		var created []explorerVerb
		for i, v := range verbs {
			if action == "install" && !present[i] {
				err = v.install()
				if err == nil {
					created = append(created, v)
				}
			} else if action == "remove" && present[i] {
				err = v.remove()
			}
			if err != nil {
				break
			}
			present[i] = action == "install"
		}
		if err == nil && link != (action == "install") {
			link, err = sendToLink(action, exe, path)
		}
		if err != nil {
			for _, v := range created {
				err = errors.Join(err, v.remove())
			}
			return err
		}
		windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify").Call(0x08000000, 0, 0, 0)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]bool{"sendTo": link, "file": present[0], "directory": present[1]})
}
