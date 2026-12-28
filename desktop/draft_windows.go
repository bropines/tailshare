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
	Paths []string
	Draft *sharedDraft
}

func (r *shareRequest) valid() bool {
	if r == nil {
		return true
	} // Reveal the running window without changing its selection.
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

func (g *desktopWindow) hasSelection() bool { return len(g.selection) > 0 || g.sharedDraft != nil }

func (c *canvas) draftPage(x, w int32) {
	d := c.sharedDraft
	title, cmd := "Текст", "text"
	if d.Kind == "link" {
		title, cmd = "Ссылка", "send"
	}
	icon := "\ue8a5"
	if d.Kind == "link" {
		icon = "\ue71b"
	}
	size := humanSize(int64(len(d.Value)))
	c.selectionCard(x, w, "Из Windows", icon, title+"  ·  "+size, "Будет отправлено всё содержимое поля.", func() {
		s, id := c.session, c.peer
		pin := s.pins.get(id)
		if !c.ask("Подтверждение отправки", fmt.Sprintf("%s • %s\n\nОтправить на %s?", title, size, cleanLabel(id))) || c.closing || c.sharedDraft != d || c.session != s || c.peer != id || s.pins.get(id) != pin {
			return
		}
		if len(c.pending) >= 32 {
			c.note("", errors.New("В очереди может быть до 32 передач"))
			return
		}
		c.clearSelection()
		c.queue(job{cmd: cmd, id: id, value: d.Value})
	})
}
