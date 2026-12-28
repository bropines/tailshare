package main

import (
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func checkExecutable(path string) error {
	if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || strings.ContainsAny(path[2:], ":\"") || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return errors.New("Выберите локальный EXE-файл")
	}
	_, err := regularFile(path)
	return err
}
func (g *desktopWindow) setHandler(value string, reset bool) {
	s, scheme := g.session, linkScheme(value)
	if scheme == "" || s == nil {
		return
	}
	prefs := s.prefs
	prefs.Apps = maps.Clone(prefs.Apps)
	if prefs.Apps == nil {
		prefs.Apps = make(map[string]string)
	}
	if reset {
		delete(prefs.Apps, scheme)
	} else {
		paths := g.files("Выберите программу для "+scheme+"://", false, false)
		if len(paths) != 1 || g.session != s {
			return
		}
		if err := checkExecutable(paths[0]); err != nil {
			g.note("", err)
			return
		}
		if !g.ask("Назначить программу в TailShare?", fmt.Sprintf("Передавать ссылки %s:// программе\n%s\n\nВыбирайте только доверенный браузер или приложение, которое поддерживает эти ссылки. Программа получит адрес одним аргументом. Настройки Windows не изменятся.", scheme, paths[0])) {
			return
		}
		prefs.Apps[scheme] = paths[0]
	}
	if g.session != s {
		return
	}
	if err := prefs.save(s.dir); err != nil {
		g.note("", err)
		return
	}
	s.prefs = prefs
	g.note("Программа для "+scheme+":// изменена", nil)
}

func (g *desktopWindow) openLink(value string) {
	s, scheme := g.session, linkScheme(value)
	if scheme == "" || s == nil {
		return
	}
	app := s.prefs.Apps[scheme]
	label := "Приложение Windows по умолчанию"
	if app != "" {
		label = app
	}
	if !g.ask("Открыть ссылку?", label+"\n\n"+value) || s != g.session {
		return
	}
	var err error
	if app == "" {
		err = windows.ShellExecute(windows.Handle(g.h), wide("open"), wide(value), nil, nil, win.SW_SHOW)
	} else if err = checkExecutable(app); err == nil {
		cmd := exec.Command(app, value)
		cmd.Dir = filepath.Dir(app)
		if err = cmd.Start(); err == nil {
			cmd.Process.Release()
		}
	}
	g.note("Ссылка передана приложению", err)
}
