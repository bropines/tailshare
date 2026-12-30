package main

import (
	"archive/zip"
	"encoding/json"
	"github.com/bropines/tailshare"
	"os"
)

// Export only the fixed report schema. Never include a profile or log tree.
func saveDoctor(path string, r tailshare.DoctorReport) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	w := zip.NewWriter(f)
	entry, err := w.Create("doctor.json")
	if err == nil {
		err = json.NewEncoder(entry).Encode(r)
	}
	if e := w.Close(); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
