package main

import (
	"archive/zip"
	"github.com/bropines/tailshare"
	"path/filepath"
	"testing"
	"time"
)

func TestDoctorCLI(t *testing.T) {
	o, err := parseCLI("doctor", []string{"--peer", "test"})
	if err != nil || o.timeout != 15*time.Second || o.samples != 3 || !isCLICommand("doctor") {
		t.Fatal(o, err)
	}
	if _, err := parseCLI("doctor", []string{"--peer", "test", "--samples", "11"}); err == nil {
		t.Fatal("bad count")
	}
	path := filepath.Join(t.TempDir(), "doctor.zip")
	if err := saveDoctor(path, tailshare.DoctorReport{Version: 1}); err != nil {
		t.Fatal(err)
	}
	if err := saveDoctor(path, tailshare.DoctorReport{}); err == nil {
		t.Fatal("overwrite")
	}
	f, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if len(f.File) != 1 || f.File[0].Name != "doctor.json" {
		t.Fatal(f.File)
	}
}
