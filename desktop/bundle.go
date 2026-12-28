package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/bropines/tailshare"
)

func gatherBundle(id string, paths []string, inline []tailshare.Part) (job, error) {
	if err := tailshare.ValidateParts(inline); err != nil {
		return job{}, err
	}
	if len(paths) > 4096-len(inline) {
		return job{}, tailshare.ErrFile
	}
	j := job{cmd: "files", id: id, inline: append([]tailshare.Part(nil), inline...)}
	if len(paths) > 0 {
		files, err := gather(id, paths, true)
		if err != nil {
			return job{}, err
		}
		if files.cmd == "files" {
			j.parts = files.parts
		} else {
			j.parts = []job{files}
		}
	}
	return j, nil
}

// File paths must be separate, explicit arguments. A downloaded JSON
// document must never be able to select local files for upload.
func readParts(path string, in io.Reader) ([]tailshare.Part, error) {
	if path != "-" {
		f, _, err := openChecked(path, nil)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit || !utf8.Valid(data) {
		return nil, errUsage
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var parts []tailshare.Part
	if tok, err := d.Token(); err != nil || tok != json.Delim('[') {
		return nil, errUsage
	}
	for d.More() {
		var part tailshare.Part
		if len(parts) >= 128 || d.Decode(&part) != nil {
			return nil, errUsage
		}
		parts = append(parts, part)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim(']') {
		return nil, errUsage
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errUsage
	}
	return parts, tailshare.ValidateParts(parts)
}

func contentLabel(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".vcf", ".vcard":
		return "Контакты"
	case ".ics", ".ifb":
		return "Календарь"
	case ".geojson", ".gpx", ".kml":
		return "Геоданные"
	case ".md", ".markdown":
		return "Заметка"
	case ".wav", ".mp3", ".ogg", ".opus", ".m4a", ".flac", ".aac":
		return "Аудио"
	case ".mp4", ".webm", ".avi", ".mkv", ".mov", ".m4v":
		return "Видео"
	}
	return ""
}
