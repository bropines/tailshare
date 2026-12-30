package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bropines/tailshare"
)

func (p settings) cache(dir string) tailshare.CacheConfig {
	return tailshare.CacheConfig{Dir: filepath.Join(dir, "drive-cache"), RAMBytes: p.RAM << 20, DiskBytes: p.Disk << 20, Prefetch: p.Prefetch && !p.Eco}
}
func cacheLease(dir string, needed bool) (func(), error) {
	if !needed {
		return func() {}, nil
	}
	f, err := os.OpenFile(filepath.Join(dir, "drive.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if tryLockInbox(f) != nil {
		f.Close()
		return nil, tailshare.ErrBusy
	}
	return func() { f.Close() }, nil
}
func shareTree(ctx context.Context, e *tailshare.Engine, profile, id, pin, path string, ttl time.Duration, ready func() error) error {
	j, err := makeFolderJob(id, path)
	if err != nil {
		return err
	}
	folder, err := filepath.EvalSymlinks(j.value)
	if err != nil {
		return err
	}
	private, err := filepath.EvalSymlinks(filepath.Dir(profile))
	if err != nil {
		return err
	}
	protected, err := os.Stat(private)
	if err != nil {
		return err
	}
	for _, check := range []struct {
		path  string
		other os.FileInfo
	}{{folder, protected}, {private, j.source}} {
		for path := check.path; ; path = filepath.Dir(path) {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			if os.SameFile(info, check.other) {
				return errors.New("private TailShare folder")
			}
			if path == filepath.Dir(path) {
				break
			}
		}
	}
	return j.withManifest(ctx, func(items []tailshare.Item) error {
		life, cancel := context.WithTimeout(ctx, ttl)
		defer cancel()
		if err := e.PublishDrive(life, id, pin, items, ttl); err != nil {
			return err
		}
		defer e.StopDrive()
		if err := ready(); err != nil {
			return err
		}
		<-life.Done()
		return nil
	})
}

type driveResult struct {
	msg                     uiMsg
	share, done, web, mount bool
}
type drivePanel struct {
	events             chan driveResult
	share, read, mount context.CancelFunc
	web                bool
}

func (p *drivePanel) start(s *guiSession, c uiCommand, w *sync.WaitGroup, web bool) error {
	if web && c.Cmd != "drive-list" && c.Cmd != "drive-preview" && c.Cmd != "drive-thumbnail" {
		return errUsage
	}
	switch c.Cmd {
	case "drive-unmount":
		if p.mount == nil {
			return tailshare.ErrFile
		}
		p.mount()
		return nil
	case "drive-stop":
		if p.share == nil {
			return tailshare.ErrFile
		}
		p.share()
		return nil
	case "drive-cancel":
		if p.read != nil && p.web == web {
			p.read()
		}
		return nil
	case "drive-remove":
		if c.ID != "" || c.FP != "" {
			return errUsage
		}
	case "drive-clear", "drive-pins":
	case "drive-thumbnail", "drive-mount", "drive-list", "drive-get", "drive-share", "drive-pin", "drive-preview":
		offline := c.ID == "" && c.FP == "" && (c.Cmd == "drive-get" || c.Cmd == "drive-preview" || c.Cmd == "drive-thumbnail") && !web
		if !offline && (c.ID == "" || c.FP == "" || s.pins.get(c.ID) != c.FP) {
			return tailshare.ErrUntrusted
		}
	default:
		return errUsage
	}
	mount := c.Cmd == "drive-mount"
	sharing := c.Cmd == "drive-share"
	if sharing && p.share != nil || mount && p.mount != nil || !mount && !sharing && p.read != nil {
		return tailshare.ErrBusy
	}
	ctx, cancel := context.WithCancel(s.ctx)
	if mount {
		p.mount = cancel
	} else if sharing {
		p.share = cancel
	} else {
		p.read = cancel
		p.web = web
	}
	ch := p.events
	w.Go(func() {
		defer cancel()
		emit := func(m uiMsg, done bool) error {
			m["type"] = "drive"
			m = correlated(c.Request, m)
			m["peer"] = c.ID
			select {
			case ch <- driveResult{m, sharing, done, web, mount}:
				return nil
			case <-s.ctx.Done():
				return s.ctx.Err()
			}
		}
		var err error
		m := uiMsg{"action": strings.TrimPrefix(c.Cmd, "drive-")}
		if mount {
			mounted := false
			rows, listErr := s.engine.ListDrive(ctx, c.ID)
			err = listErr
			if err == nil {
				project := projectCatalog
				if project == nil {
					project = serveCatalog
				}
				prefs := s.prefs
				// Native projection uses a separate in-memory reader, leaving disk pins available.
				prefs.Disk = 0
				err = project(ctx, s.engine, c.ID, s.dir, prefs, rows, time.Hour, driveReady(func(path string) error {
					mounted = true
					return emit(uiMsg{"action": "mount", "value": path}, false)
				}))
			}
			m["action"] = "unmount"
			if mounted && err != nil {
				m["value"] = err.Error()
				err = nil
			} else if ctx.Err() != nil && err == context.Canceled {
				err = nil
			}
		} else if sharing {
			if !filepath.IsAbs(c.Value) {
				err = errUsage
			} else if hostValidate != nil {
				err = hostValidate([]string{c.Value})
			}
			if err == nil {
				err = shareTree(ctx, s.engine, s.dir, c.ID, c.FP, c.Value, time.Hour, func() error { return emit(uiMsg{"action": "share"}, false) })
			}
			m["action"] = "stop"
		} else {
			err = s.readDrive(ctx, c, m)
		}
		if err != nil {
			if ctx.Err() != nil {
				m = uiMsg{"action": "cancel"}
			} else {
				m = uiMsg{"action": "error", "value": err.Error()}
			}
		}
		emit(m, true)
	})
	return nil
}

func (s *guiSession) readDrive(ctx context.Context, c uiCommand, m uiMsg) error {
	if c.Cmd == "drive-list" {
		rows, err := s.engine.ListDrive(ctx, c.ID)
		m["items"] = rows
		return err
	}
	cfg := s.prefs.cache(s.dir)
	if c.ID == "" && (c.Cmd == "drive-preview" || c.Cmd == "drive-get" || c.Cmd == "drive-thumbnail" || c.Cmd == "drive-remove") {
		cfg.DiskBytes = 64 << 30
	}
	unlock, err := cacheLease(s.dir, cfg.DiskBytes > 0 || c.Cmd == "drive-clear" || c.Cmd == "drive-pins")
	if err != nil {
		return err
	}
	defer unlock()
	switch c.Cmd {
	case "drive-clear":
		return tailshare.ClearDriveCache(cfg.Dir)
	case "drive-pins":
		rows, err := tailshare.PinnedEntries(ctx, cfg.Dir)
		if err != nil {
			return err
		}
		m["items"] = rows
		return nil
	}
	var r *tailshare.SmartReader
	if c.ID == "" {
		r, err = tailshare.OpenPinnedDrive(ctx, c.Value, cfg)
	} else {
		src, openErr := s.engine.OpenDrive(ctx, c.Value, c.ID)
		if openErr != nil {
			return openErr
		}
		r, err = src.SmartReader(ctx, cfg)
	}
	if err != nil {
		return err
	}
	defer r.Close()
	switch c.Cmd {
	case "drive-thumbnail":
		data, err := thumbnail(ctx, r, r.SHA256())
		m["value"] = data
		return err
	case "drive-remove":
		return r.Clear()
	case "drive-pin":
		if len(c.Paths) == 1 {
			return r.PinNamed(ctx, filepath.Base(c.Paths[0]))
		}
		return r.Pin(ctx)
	case "drive-get":
		if len(c.Paths) != 1 || !filepath.IsAbs(c.Paths[0]) {
			return errUsage
		}
		reused, err := saveDrive(ctx, r, c.Paths[0], nil)
		if err == nil {
			m["reused"] = reused
		}
		return err
	case "drive-preview":
		var b bytes.Buffer
		if err := r.WriteRange(ctx, &b, 0, min(65536, r.Size())); err != nil {
			return err
		}
		data := b.Bytes()
		if r.Size() > 65536 {
			for i := 0; i < 3 && !utf8.Valid(data); i++ {
				data = data[:len(data)-1]
			}
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return errors.New("UTF-8 text only")
		}
		m["value"] = string(data)
		return nil
	}
	return errUsage
}

// Both the plain SDK and a cache-backed reader verify every extent and the
// complete SHA-256 before returning successfully. Never expose a partial copy.
type driveFetcher interface {
	Size() int64
	Fetch(context.Context, io.Writer, *os.File) (int64, error)
}

func saveDrive(ctx context.Context, r driveFetcher, path string, basis *os.File) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return 0, err
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		return 0, fmt.Errorf("destination unavailable")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tailshare-drive-*")
	if err != nil {
		return 0, err
	}
	created, err := f.Stat()
	if err != nil {
		f.Close()
		return 0, err
	}
	// A concurrent replacement must never be published or removed.
	owned := func() bool {
		info, err := os.Lstat(f.Name())
		return err == nil && info.Mode().IsRegular() && os.SameFile(created, info)
	}
	defer func() {
		if owned() {
			os.Remove(f.Name())
		}
	}()
	defer f.Close()
	saved, err := r.Fetch(ctx, f, basis)
	if err != nil {
		return saved, err
	}
	info, err := f.Stat()
	if err != nil {
		return saved, err
	}
	if info.Size() != r.Size() {
		return saved, tailshare.ErrFile
	}
	if err = f.Sync(); err != nil {
		return saved, err
	}
	if err = f.Close(); err != nil {
		return saved, err
	}
	if !owned() {
		return saved, tailshare.ErrFile
	}
	if err = markDownload(f.Name()); err != nil {
		return saved, err
	}
	if err = ctx.Err(); err != nil {
		return saved, err
	}
	return saved, os.Link(f.Name(), path)
}

type driveReady func(string) error

func (ready driveReady) Write(b []byte) (int, error) {
	var details struct{ Path, URL string }
	if err := json.Unmarshal(b, &details); err != nil {
		return 0, err
	}
	value := details.Path
	if value == "" {
		value = details.URL
	}
	if value == "" {
		return 0, tailshare.ErrFile
	}
	if err := ready(value); err != nil {
		return 0, err
	}
	return len(b), nil
}
