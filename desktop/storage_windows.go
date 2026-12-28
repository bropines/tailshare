package main

import (
	"errors"
	"os"
	"path/filepath"
)

// Decide once, before the GUI, CLI or shell endpoint opens any profile.
var portablePath, portableErr = detectPortable()

func detectPortable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return portableAt(filepath.Dir(exe))
}

func portableAt(base string) (string, error) {
	marker := filepath.Join(base, "TailShare.portable")
	st, err := os.Lstat(marker)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil || !st.Mode().IsRegular() || localSelection([]string{marker}) != nil {
		return "", errors.New("invalid TailShare.portable marker or non-local folder")
	}
	dir := filepath.Join(base, "Data")
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if err := localSelection([]string{dir}); err != nil {
		return "", errors.New("invalid portable Data directory")
	}
	f, err := os.CreateTemp(dir, ".write-test-")
	if err != nil {
		return "", err
	}
	f.Close()
	return dir, os.Remove(f.Name())
}

func init() {
	storageRoot = portablePath
	storageErr = portableErr
}
