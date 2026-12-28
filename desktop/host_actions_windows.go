//go:build !legacy_gui

package main

import (
	"errors"
	"github.com/bropines/tailshare"
	"golang.org/x/sys/windows"
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
)

func init() {
	hostBrowse = func(url string) error { return windows.ShellExecute(0, wide("open"), wide(url), nil, nil, 1) }
	hostImage = clipImageJob
	hostValidate = localSelection
	hostLocal = hostAction
}

// Only the bundled UI can request an action, after a user gesture.
// The link must come from the backend's history of accepted offers.
func hostAction(s *guiSession, c uiCommand, e tailshare.Event) error {
	if c.Cmd == "inbox" {
		return windows.ShellExecute(0, wide("open"), wide(filepath.Join(s.dir, "inbox")), nil, nil, 1)
	}
	scheme := linkScheme(e.URL)
	if scheme == "" || !c.Accepted {
		return tailshare.ErrLink
	}
	if c.Cmd == "handler" {
		prefs := s.prefs
		prefs.Apps = maps.Clone(prefs.Apps)
		if prefs.Apps == nil {
			prefs.Apps = map[string]string{}
		}
		if c.Value == "" {
			delete(prefs.Apps, scheme)
		} else {
			if err := verifyHandler(c.Value); err != nil {
				return err
			}
			prefs.Apps[scheme] = c.Value
		}
		if err := prefs.save(s.dir); err != nil {
			return err
		}
		s.prefs = prefs
		return nil
	}
	app := s.prefs.Apps[scheme]
	if app == "" {
		return windows.ShellExecute(0, wide("open"), wide(e.URL), nil, nil, 1)
	}
	if err := verifyHandler(app); err != nil {
		return err
	}
	cmd := exec.Command(app, e.URL)
	cmd.Dir = filepath.Dir(app)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
func verifyHandler(path string) error {
	if !strings.EqualFold(filepath.Ext(path), ".exe") || localSelection([]string{path}) != nil {
		return errors.New("Выберите локальный EXE без ссылок")
	}
	_, err := regularFile(path)
	return err
}
