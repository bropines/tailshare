package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bropines/tailshare"
)

func runDrive(ctx context.Context, api localAPI, args []string, out io.Writer) error {
	if len(args) < 1 {
		return errUsage
	}
	if args[0] == "offline" {
		return offlineDrive(ctx, args[1:], out)
	}
	fs := flag.NewFlagSet("drive", flag.ContinueOnError)
	disk := fs.Int64("disk", -1, "disk cache in MiB")
	ram := fs.Int64("ram", -1, "memory cache in MiB")
	prefetch := fs.Bool("prefetch", false, "read ahead")
	ids := fs.String("peers", "", "comma-separated trusted IDs")
	basis := fs.String("basis", "", "local reference")
	ttl := fs.Duration("ttl", time.Hour, "share lifetime")
	off := fs.Int64("offset", 0, "first byte")
	length := fs.Int64("length", 0, "byte count")
	if fs.Parse(args[1:]) != nil || *ids == "" || *ttl <= 0 || *ttl > 24*time.Hour || *off < 0 || *length < 0 {
		return errUsage
	}
	switch args[0] {
	case "ls", "dav", "project-folder":
		if fs.NArg() != 0 || *basis != "" || strings.Contains(*ids, ",") {
			return errUsage
		}
	case "share":
		if fs.NArg() != 1 || *basis != "" || strings.Contains(*ids, ",") {
			return errUsage
		}
	case "serve", "cat", "mount", "project", "pin":
		if fs.NArg() != 1 || *basis != "" {
			return errUsage
		}
	case "get":
		if fs.NArg() != 2 {
			return errUsage
		}
	default:
		return errUsage
	}
	if args[0] != "cat" && (*off != 0 || *length != 0) {
		return errUsage
	}
	peers := strings.Split(*ids, ",")
	if len(peers) > 16 {
		return errUsage
	}
	n, _, err := (cliOptions{id: peers[0]}).route(ctx, api)
	if err != nil {
		return err
	}
	dir, err := configDir(n.profile)
	if err != nil {
		return err
	}
	pins, err := openPins(dir)
	if err != nil {
		return err
	}
	allowed := map[string]string{}
	for _, id := range peers {
		if pins.get(id) == "" || allowed[id] != "" {
			return tailshare.ErrUntrusted
		}
		allowed[id] = pins.get(id)
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
	if err != nil {
		return err
	}
	prefs, err := loadSettings(dir)
	if err != nil {
		return err
	}
	if *ram < -1 || *disk < -1 {
		return errUsage
	}
	if *ram >= 0 {
		prefs.RAM = *ram
	}
	if *disk >= 0 {
		prefs.Disk = *disk
	}
	if *prefetch {
		prefs.Prefetch = true
	}
	if err = prefs.validate(); err != nil {
		return err
	}
	cfg := tailshare.Config{Certificate: cert, Identify: n.identify, Dial: n.dial, MaxInboxBytes: prefs.Quota, BytesPerSecond: prefs.Rate, LowPower: prefs.Eco, MaxStreams: prefs.Streams,
		Pin: func(id string) string {
			p, err := openPins(dir)
			if err != nil || p.get(id) != allowed[id] {
				return ""
			}
			return allowed[id]
		}, Event: func(tailshare.Event) {}}
	enc := json.NewEncoder(out)
	if args[0] == "share" {
		ln, e, err := listenAndOpen(n, nil, net.Listen, cfg)
		if err != nil {
			return err
		}
		defer ln.Close()
		defer e.Close()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- e.Serve(ln); cancel() }()
		err = shareTree(ctx, e, dir, peers[0], allowed[peers[0]], fs.Arg(0), *ttl, func() error { return enc.Encode(uiMsg{"peer": peers[0], "ttl": ttl.String()}) })
		select {
		case serveErr := <-done:
			if serveErr != nil {
				return serveErr
			}
		default:
		}
		return err
	}
	if args[0] == "serve" {
		st, err := os.Lstat(fs.Arg(0))
		if err != nil || !st.Mode().IsRegular() {
			return tailshare.ErrFile
		}
		f, err := os.Open(fs.Arg(0))
		if err != nil {
			return err
		}
		defer f.Close()
		actual, err := f.Stat()
		if err != nil || !os.SameFile(st, actual) {
			return tailshare.ErrFile
		}
		cfg.Drive, err = tailshare.NewDrive(ctx, f, allowed)
		if err != nil {
			return err
		}
		ln, e, err := listenAndOpen(n, nil, net.Listen, cfg)
		if err != nil {
			return err
		}
		defer ln.Close()
		defer e.Close()
		if err := enc.Encode(uiMsg{"id": cfg.Drive.ID(), "bytes": actual.Size(), "ttl": ttl.String()}); err != nil {
			return err
		}
		ctx, stop := context.WithTimeout(ctx, *ttl)
		defer stop()
		finish := context.AfterFunc(ctx, func() { e.Close() })
		defer finish()
		err = e.Serve(ln)
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	e, err := tailshare.New(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
	if args[0] == "ls" || args[0] == "dav" || args[0] == "project-folder" {
		rows, err := e.ListDrive(ctx, peers[0])
		if err != nil {
			return err
		}
		if args[0] == "project-folder" {
			if projectCatalog == nil {
				return fmt.Errorf("folder projection unavailable on this system")
			}
			return projectCatalog(ctx, e, peers[0], dir, prefs, rows, *ttl, out)
		}
		if args[0] == "dav" {
			return serveCatalog(ctx, e, peers[0], dir, prefs, rows, *ttl, out)
		}
		return enc.Encode(rows)
	}
	r, err := e.OpenDrive(ctx, fs.Arg(0), peers...)
	if err != nil {
		return err
	}
	if args[0] != "get" || (*basis == "" && (prefs.RAM > 0 || prefs.Disk > 0 || prefs.Prefetch)) {
		cfg := prefs.cache(dir)
		release, err := cacheLease(dir, cfg.DiskBytes > 0)
		if err != nil {
			return err
		}
		defer release()
		reader, err := r.SmartReader(ctx, cfg)
		if err != nil {
			return err
		}
		defer reader.Close()
		if args[0] == "pin" {
			if err = reader.Pin(ctx); err != nil {
				return err
			}
			return enc.Encode(uiMsg{"profile": n.profile, "id": fs.Arg(0), "bytes": r.Size()})
		}
		if args[0] == "get" {
			if err = saveDrive(ctx, reader, fs.Arg(1)); err != nil {
				return err
			}
			return enc.Encode(uiMsg{"bytes": r.Size(), "sha256": r.SHA256(), "reused": 0})
		}
		if args[0] == "project" {
			if projectDrive == nil {
				return fmt.Errorf("project requires Windows x64 or ARM64")
			}
			return projectDrive(ctx, reader, dir, *ttl, out)
		}
		if args[0] == "mount" {
			return serveDriveStream(ctx, reader, *ttl, out)
		}
		if args[0] == "cat" {
			if *off > r.Size() || *length > r.Size()-*off {
				return errUsage
			}
			if *length == 0 {
				*length = r.Size() - *off
			}
			if *off == 0 && *length == r.Size() {
				_, err = r.Fetch(ctx, out, nil)
				return err
			}
			return reader.WriteRange(ctx, out, *off, *length)
		}
	}
	var ref *os.File
	if *basis != "" {
		ref, err = os.Open(*basis)
		if err != nil {
			return err
		}
		defer ref.Close()
	}
	path, err := filepath.Abs(fs.Arg(1))
	if err != nil {
		return err
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		return fmt.Errorf("destination unavailable")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tailshare-drive-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	saved, err := r.Fetch(ctx, f, ref)
	if err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = markDownload(f.Name()); err != nil {
		return err
	}
	if err = os.Link(f.Name(), path); err != nil {
		return err
	}
	return enc.Encode(uiMsg{"bytes": r.Size(), "sha256": r.SHA256(), "reused": saved})
}

// Offline commands use a profile digest emitted by pin. They never query LocalAPI.
func offlineDrive(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 || !validPin(args[0]) {
		return errUsage
	}
	dir, err := configDir(args[0])
	if err != nil {
		return err
	}
	unlock, err := cacheLease(dir, true)
	if err != nil {
		return err
	}
	defer unlock()
	cfg := settings{Disk: 65536}.cache(dir)
	enc := json.NewEncoder(out)
	switch {
	case args[1] == "list" && len(args) == 2:
		ids, err := tailshare.ListPinned(cfg.Dir)
		if err != nil {
			return err
		}
		return enc.Encode(append([]string{}, ids...))
	case args[1] == "clear" && len(args) == 2:
		if err := tailshare.ClearDriveCache(cfg.Dir); err != nil {
			return err
		}
		return enc.Encode(uiMsg{"cleared": true})
	case args[1] == "remove" && len(args) == 3:
		r, err := tailshare.OpenPinnedDrive(ctx, args[2], cfg)
		if err != nil {
			return err
		}
		defer r.Close()
		if err = r.Clear(); err != nil {
			return err
		}
		return enc.Encode(uiMsg{"removed": args[2]})
	case args[1] == "get" && len(args) == 4:
		r, err := tailshare.OpenPinnedDrive(ctx, args[2], cfg)
		if err != nil {
			return err
		}
		defer r.Close()
		if err = saveDrive(ctx, r, args[3]); err != nil {
			return err
		}
		return enc.Encode(uiMsg{"bytes": r.Size(), "sha256": r.SHA256()})
	}
	return errUsage
}
