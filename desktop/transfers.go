package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bropines/tailshare"
)

type job struct {
	ticket         string
	request        string
	cmd, id, value string
	source         os.FileInfo
	pin            string
	parts          []job
	inline         []tailshare.Part
	remove         func()
}

func parseLine(line string) ([]string, error) {
	words := strings.Fields(line)
	if len(words) < 3 {
		return words, nil
	}
	cmd := words[0]
	if cmd != "file" && cmd != "folder" && cmd != "zip" && cmd != "text" && cmd != "save" {
		return words, nil
	}
	rest := strings.TrimSpace(line)
	for _, word := range words[:2] {
		rest = strings.TrimSpace(strings.TrimPrefix(rest, word))
	}
	args := words[:2:2]
	if cmd == "text" {
		return append(args, rest), nil
	}
	for rest != "" {
		var item string
		if rest[0] == '"' {
			var ok bool
			item, rest, ok = strings.Cut(rest[1:], "\"")
			if !ok || (len(rest) > 0 && rest[0] != ' ' && rest[0] != '\t') {
				return nil, errors.New("invalid quoted path")
			}
		} else {
			index := strings.IndexAny(rest, " \t")
			if index < 0 {
				index = len(rest)
			}
			item, rest = rest[:index], rest[index:]
		}
		if item == "" {
			return nil, errors.New("empty path")
		}
		args = append(args, item)
		rest = strings.TrimSpace(rest)
	}
	return args, nil
}

// openChecked compares the opened handle with both the path and the
// optional queue snapshot. Callers must read this handle without reopening.
func openChecked(path string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("expected a regular file, not a symlink or directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	same := func(st os.FileInfo) bool {
		return os.SameFile(info, st) && info.Size() == st.Size() && info.ModTime().Equal(st.ModTime())
	}
	if !info.Mode().IsRegular() || !same(before) || (expected != nil && !same(expected)) {
		f.Close()
		return nil, nil, errors.New("source changed, select it again")
	}
	return f, info, nil
}

// Capture handle-based file identity before queuing. On Windows a path-only
// Lstat result can defer its file index lookup until SameFile is called.
func regularFile(path string) (os.FileInfo, error) {
	f, info, err := openChecked(path, nil)
	if err != nil {
		return nil, err
	}
	return info, f.Close()
}

func validateText(value string) error {
	if len(value) == 0 || len(value) > 64<<10 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return errors.New("expected nonempty UTF-8 text up to 64 KiB, without NUL")
	}
	return nil
}

func (j job) send(ctx context.Context, e *tailshare.Engine) error {
	switch j.cmd {
	case "send":
		return e.SendLink(ctx, j.id, j.value)
	case "probe":
		return e.Probe(ctx, j.id)
	case "text", "clipboard":
		return e.SendText(ctx, j.id, j.value)
	case "folder", "files":
		return j.withManifest(ctx, func(items []tailshare.Item) error {
			if len(j.inline) > 0 {
				return e.SendBundle(ctx, j.id, items, j.inline)
			}
			return e.SendBatch(ctx, j.id, items)
		})
	case "zip":
		path, cleanup, err := zipJob(ctx, j)
		if err != nil {
			return err
		}
		defer cleanup()
		return e.SendFile(ctx, j.id, path, filepath.Base(path), "application/zip")
	case "file":
		f, _, err := openChecked(j.value, j.source)
		if err != nil {
			return err
		}
		defer f.Close()
		var data [512]byte
		n, err := f.ReadAt(data[:], 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		return e.SendOpenFile(ctx, j.id, f, filepath.Base(j.value), http.DetectContentType(data[:n]))
	}
	return errors.New("unsupported transfer")
}

func (c *console) finish(ctx context.Context, r result) {
	c.finishJob(r.a)
	if r.err != nil && !r.a.discarded {
		c.recordFailure(r.a, r.err)
		f := c.failures[0]
		fmt.Fprintf(c.out, "%s %q → %q. ", f.tag, f.label, f.peer)
		if f.retry != nil {
			fmt.Fprintf(c.out, "Use retry %s. ", f.tag)
		}
	}
	fmt.Fprintln(c.out, r.msg)
	c.start(ctx)
}

func (c *console) transfer(ctx context.Context, a []string) error {
	cmd := a[0]
	switch {
	case (cmd == "pause" || cmd == "discard") && len(a) == 2:
		if strings.HasPrefix(a[1], "out-") {
			target := c.get(a[1])
			if target == nil {
				return tailshare.ErrOffer
			}
			if cmd == "discard" {
				target.discarded = true
				target.discard()
			} else {
				target.cancel()
			}
			return nil
		}
		if cmd == "discard" {
			return c.engine.CancelAndDiscard(a[1])
		}
		return c.engine.Cancel(a[1])
	case cmd == "cancel" && len(a) == 2:
		return c.engine.Cancel(a[1])
	case cmd == "clear" && len(a) == 1:
		c.clear()

		return nil
	case cmd == "queue" && len(a) == 1:
		fmt.Fprintf(c.out, "Active: %d, waiting: %d\n", len(c.running), len(c.pending))
		for _, a := range c.running {
			fmt.Fprintf(c.out, "Active %s %s → %q\n", a.tag, a.cmd, a.id)
		}
		for _, j := range c.pending {
			fmt.Fprintf(c.out, "%s → %q\n", j.cmd, j.id)
		}
		for _, f := range c.failures {
			fmt.Fprintf(c.out, "Failed %s %q → %q: %q, retryable=%t\n", f.tag, f.label, f.peer, f.reason, f.retry != nil)
		}
		return nil
	case cmd == "retry" && len(a) <= 2:
		tag := ""
		if len(a) == 2 {
			tag = a[1]
		}
		if err := c.retryFailure(tag, c.pins); err != nil {
			return err
		}
		c.start(ctx)
		return nil
	case (cmd == "copy" && len(a) == 2) || (cmd == "save" && len(a) == 3):
		for _, e := range c.history {
			if e.ID != a[1] {
				continue
			}
			if cmd == "save" && e.Path != "" {
				if e.Kind == "batch" {
					return exportBatch(e.Path, a[2])
				}
				return export(e.Path, a[2])
			}
			if cmd == "copy" && e.URL != "" {
				return writeClip(e.URL)
			}
			if cmd == "copy" && e.Text != "" {
				return writeClip(e.Text)
			}
		}
		return errors.New("no matching item among the last 16 received")
	case (cmd == "send" || cmd == "text") && len(a) == 3, (cmd == "probe" || cmd == "clipboard" || cmd == "clipboard-image") && len(a) == 2, cmd == "file" && len(a) >= 3, (cmd == "folder" || cmd == "zip") && len(a) == 3:
	default:
		fmt.Fprintln(c.out, help)
		return nil
	}
	id := a[1]
	if c.pins.get(id) == "" {
		return tailshare.ErrUntrusted
	}
	if len(c.pending) >= 32 {
		return errors.New("queue capacity is 32")
	}
	j := job{cmd: cmd, id: id}
	if len(a) > 2 {
		j.value = a[2]
	}
	var err error
	switch cmd {
	case "clipboard-image":
		j, err = clipImageJob(id)
	case "clipboard", "text":
		if cmd == "clipboard" {
			j.value, err = readClip()
		}
		if err == nil {
			err = validateText(j.value)
		}
	case "folder", "zip":
		j, err = makeFolderJob(id, j.value)
		j.cmd = cmd
	case "file":
		j, err = gather(id, a[2:], false)
	}
	if err != nil {
		return err
	}
	j.pin = c.pins.get(id)
	c.pending = append(c.pending, j)
	c.start(ctx)
	return nil
}

func export(src, dst string) error {
	f, _, err := openChecked(src, nil)
	if err != nil {
		return err
	}
	defer f.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = markDownload(dst); err == nil {
		_, err = io.Copy(out, f)
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

func (c *console) onEvent(e tailshare.Event) {
	if c.lastProgress == nil {
		c.lastProgress = make(map[string]time.Time)
	}
	if e.Type != "progress" {
		delete(c.lastProgress, e.ID)
	}
	switch e.Type {
	case "offer":
		fmt.Fprintf(c.out, "%s %q from %q (%d bytes). Type accept %s or reject %s\n", e.Kind, e.Name, e.PeerID, e.Total, e.ID, e.ID)
		c.notify("Incoming transfer. Review and accept or reject in the console.")
	case "received":
		c.history = append([]tailshare.Event{e}, c.history...)
		if len(c.history) > 16 {
			clear(c.history[16:])
			c.history = c.history[:16]
		}
		if e.Path != "" {
			fmt.Fprintf(c.out, "Received %q from %q at %q. Export with save %s <new-path>\n", e.Name, e.PeerID, e.Path, e.ID)
		} else {
			fmt.Fprintf(c.out, "Received from %q: %q. Type copy %s to copy.\n", e.PeerID, e.Text+e.URL, e.ID)
		}
		c.notify("Transfer received. See the console for details.")
	case "hashing":
		fmt.Fprintf(c.out, "Calculating SHA-256 for %q before sending to %q.\n", e.Name, e.PeerID)
	case "progress":
		if time.Since(c.lastProgress[e.ID]) < time.Second && e.Done < e.Total {
			return
		}
		if len(c.lastProgress) > 128 {
			clear(c.lastProgress)
		}
		c.lastProgress[e.ID] = time.Now()
		direction := "Receiving"
		if e.Outgoing {
			direction = "Sending"
		}
		fmt.Fprintf(c.out, "%s %s: %d/%d bytes%s\n", direction, e.ID, e.Done, e.Total, rateText(e))
	default:
		fmt.Fprintf(c.out, "%s %s\n", e.ID, e.Type)
	}
}
