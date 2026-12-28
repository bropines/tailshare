package main

import (
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
)

const maxClipBytes = 64 << 20

// Keep an immutable private snapshot for queued clipboard sends. The native
// frontend may release its temporary file as soon as the import is acknowledged.
func clipboardPNG(id string, write func(io.Writer) error) (job, error) {
	dir, err := os.MkdirTemp(storageRoot, "tailshare-clipboard-*")
	if err != nil {
		return job{}, err
	}
	path := filepath.Join(dir, "Clipboard.png")
	clear := func() { os.Remove(path); os.Remove(dir) }
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		clear()
		return job{}, err
	}
	err = write(f)
	if err == nil {
		_, err = f.Seek(0, 0)
	}
	if err == nil {
		cfg, e := png.DecodeConfig(f)
		if e != nil || cfg.Width > 32768 || cfg.Height > 32768 || int64(cfg.Width)*int64(cfg.Height) > 32<<20 {
			err = errors.New("expected PNG up to 32 megapixels")
		}
	}
	st, e := f.Stat()
	closeErr := f.Close()
	if err == nil {
		err = e
	}
	if err == nil {
		err = closeErr
	}
	if err == nil && st.Size() > maxClipBytes {
		err = errors.New("clipboard PNG exceeds 64 MiB")
	}
	if err != nil {
		clear()
		return job{}, err
	}
	return job{cmd: "file", id: id, value: path, source: st, remove: clear}, nil
}

func importPNG(id, path string) (job, error) {
	f, st, err := openChecked(path, nil)
	if err != nil {
		return job{}, err
	}
	defer f.Close()
	if st.Size() > maxClipBytes {
		return job{}, errors.New("clipboard PNG exceeds 64 MiB")
	}
	return clipboardPNG(id, func(w io.Writer) error { _, err := io.Copy(w, io.LimitReader(f, maxClipBytes+1)); return err })
}
