package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/bropines/tailshare"
)

type sharedDraft struct {
	Kind  string
	Value string
}

type shareRequest struct {
	Target string `json:",omitempty"`
	Paths  []string
	Draft  *sharedDraft
}

func (r *shareRequest) valid() bool {
	if r == nil {
		return true
	} // Reveal the running window without changing its selection.
	if r.Target != "" && ((!validPin(r.Target) && r.Target != "pair") || r.Draft != nil) {
		return false
	}
	if r.Draft == nil {
		return explorerPaths(r.Paths) == nil
	}
	d := r.Draft
	if len(r.Paths) != 0 || d.Kind != "text" && d.Kind != "link" || strings.TrimSpace(d.Value) == "" || strings.HasPrefix(d.Value, "\ufeff") {
		return false
	}
	return tailshare.ValidateParts([]tailshare.Part{{Kind: d.Kind, Value: d.Value}}) == nil
}

var errSharedDraft = errors.New("Проверьте формат и размер текста или ссылки")

func readDraft(kind string, src io.Reader) (*shareRequest, error) {
	if kind == "files" {
		data, err := io.ReadAll(io.LimitReader(src, (512<<10)+1))
		defer clear(data)
		if err != nil || len(data) > 512<<10 || !utf8.Valid(data) {
			return nil, errSharePath
		}
		var paths []string
		if json.Unmarshal(data, &paths) != nil || explorerPaths(paths) != nil {
			return nil, errSharePath
		}
		return &shareRequest{Paths: paths}, nil
	}
	limit := int64(64 << 10)
	if kind == "link" {
		limit = 16 << 10
	}
	data, err := io.ReadAll(io.LimitReader(src, limit+1))
	defer clear(data)
	if err != nil || int64(len(data)) > limit || !utf8.Valid(data) {
		return nil, errSharedDraft
	}
	r := &shareRequest{Draft: &sharedDraft{Kind: kind, Value: string(data)}}
	if !r.valid() {
		return nil, errSharedDraft
	}
	return r, nil
}

func init() {
	launchDraft = func(kind string, src io.Reader) error {
		r, err := readDraft(kind, src)
		if err != nil {
			return err
		}
		return launchWindows(r)
	}
}

// A Share Target may close its window once the local UI owns the request.
// This is not a network delivery receipt. Explorer launches without a pipe.
func signalStaged() {
	if info, err := os.Stdout.Stat(); err == nil && info.Mode()&os.ModeNamedPipe != 0 {
		fmt.Fprintln(os.Stdout, "staged")
	}
}
