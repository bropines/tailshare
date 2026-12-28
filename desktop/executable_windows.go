package main

import (
	"errors"
	"path/filepath"
	"strings"
)

func checkExecutable(path string) error {
	if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || strings.ContainsAny(path[2:], ":\"") || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return errors.New("Выберите локальный EXE-файл")
	}
	_, err := regularFile(path)
	return err
}
