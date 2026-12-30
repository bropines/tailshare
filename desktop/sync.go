package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bropines/tailshare"
	"golang.org/x/text/unicode/norm"
	"tailscale.com/client/local"
)

func runSync(ctx context.Context, args []string) error {
	return syncCLI(ctx, &local.Client{}, args, os.Stdout, os.Stderr)
}
func syncCLI(ctx context.Context, api localAPI, args []string, out, diag io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}

	if args[0] == "exchange" || args[0] == "history" || args[0] == "restore" {
		return syncCommand(ctx, api, args, out, diag)
	}
	if args[0] == "inbox" {
		// Reuse the one-shot receiver, including its inbox lock, receipt and exclusive export.
		fs := flag.NewFlagSet("sync inbox", flag.ContinueOnError)
		peer := fs.String("peer", "", "verified sender")
		accept := fs.Bool("accept", false, "allow one batch")
		limit := fs.Int64("max-bytes", -1, "maximum batch bytes")
		timeout := fs.Duration("timeout", 30*time.Minute, "operation deadline")
		output := fs.String("output", "", "optional new export directory")
		if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || !*accept || *limit < 0 || strings.HasPrefix(*peer, "lan:") {
			return errUsage
		}
		opts := []string{"--kind", "batch", "--accept", "--peer", *peer, "--max-bytes", fmt.Sprint(*limit), "--timeout", timeout.String()}
		if *output != "" {
			opts = append(opts, "--output", *output)
		}
		return oneShot(ctx, api, "receive", opts, nil, out, diag)
	}
	fs := flag.NewFlagSet("sync push", flag.ContinueOnError)
	var conditions syncConditions
	conditions.flags(fs)
	id := fs.String("peer", "", "verified receiver")
	full := fs.Bool("full", false, "send all files")
	dry := fs.Bool("dry-run", false, "preview local changes")
	timeout := fs.Duration("timeout", 30*time.Minute, "operation deadline")
	if args[0] != "push" || fs.Parse(args[1:]) != nil || fs.NArg() != 1 || *id == "" || strings.TrimSpace(*id) != *id || *timeout <= 0 {
		return errUsage
	}
	ctx, unwatch, err := conditions.watch(ctx)
	if err != nil {
		return err
	}
	defer unwatch()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	n, _, err := (cliOptions{id: *id}).route(ctx, api)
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
	pin := pins.get(*id)
	if pin == "" {
		return tailshare.ErrUntrusted
	}
	j, err := makeFolderJob(*id, fs.Arg(0))
	if err != nil {
		return err
	}
	key := sha256.Sum256([]byte(*id + "\x00" + pin + "\x00" + j.value))
	state := filepath.Join(dir, fmt.Sprintf("sync-%x.json", key))
	return syncPushProtected(ctx, j, state, filepath.Dir(dir), *full, *dry, out, func(items []tailshare.Item) error {
		cert, err := tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
		if err != nil {
			return err
		}
		prefs, err := loadSettings(dir)
		if err != nil {
			return err
		}
		e, err := tailshare.New(tailshare.Config{Authorize: profileACL(dir), Certificate: cert, Identify: n.identify, Dial: n.dial, ValidateReuse: n.validateReuse, BytesPerSecond: prefs.Rate, Compression: prefs.Compression, LowPower: prefs.Eco, MaxStreams: prefs.Streams, Event: func(tailshare.Event) {}, Pin: func(peer string) string {
			current, err := openPins(dir)
			if err != nil || peer != *id || current.get(peer) != pin {
				return ""
			}
			return pin
		}})
		if err != nil {
			return err
		}
		defer e.Close()
		return e.SendBatch(ctx, *id, items)
	})
}

type syncStamp struct {
	Size, Modified int64
	Dir            bool
}
type syncIndex map[string]syncStamp

func readSyncIndex(path string) (syncIndex, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, errors.New("invalid sync index")
	}
	f, _, err := openChecked(path, st)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return nil, err
	}
	var old syncIndex
	if len(data) > 1<<20 || json.Unmarshal(data, &old) != nil || old == nil || len(old) > 4096 {
		return nil, errors.New("invalid sync index")
	}
	return old, nil
}

func writeSyncIndex(path string, index any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sync-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(index)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func syncPush(ctx context.Context, j job, state string, full, dry bool, out io.Writer, send func([]tailshare.Item) error) error {
	return syncPushProtected(ctx, j, state, filepath.Dir(state), full, dry, out, send)
}
func syncPushProtected(ctx context.Context, j job, state, protected string, full, dry bool, out io.Writer, send func([]tailshare.Item) error) error {
	profile, err := os.Stat(protected)
	if err != nil {
		return err
	}
	for path := j.value; ; path = filepath.Dir(path) {
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !st.IsDir() || os.SameFile(profile, st) {
			return errors.New("profile or linked source path")
		}
		if path == filepath.Dir(path) {
			break
		}
	}
	root, err := os.OpenRoot(j.value)
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := root.Stat(".")
	if err != nil || !os.SameFile(st, j.source) {
		return errors.New("folder changed")
	}
	var old syncIndex
	if state != "" {
		old, err = readSyncIndex(state)
	}
	if err != nil {
		return err
	}
	if full {
		old = nil
	}
	next := syncIndex{}
	seen := map[string]bool{}
	var items []tailshare.Item
	var total int64
	var visit func(string, string) error
	visit = func(rel, name string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		normalized := strings.ToUpper(norm.NFC.String(name))
		if len(next) >= 4096 || len(name) > 1024 || strings.Count(name, "/") >= 32 || !portablePart(filepath.Base(name)) || seen[normalized] {
			return errors.New("unsafe, duplicate or excessive sync entries")
		}
		seen[normalized] = true
		info, err := root.Lstat(rel)
		if err != nil {
			return err
		}
		if os.SameFile(info, profile) || (!info.IsDir() && !info.Mode().IsRegular()) {
			return errors.New("cannot sync a profile, link or special file")
		}
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
		stamp := syncStamp{Dir: info.IsDir()}
		if !info.IsDir() {
			stamp.Size, stamp.Modified = info.Size(), info.ModTime().UnixNano()
		}
		next[key] = stamp
		if before, ok := old[key]; !ok || before != stamp {
			item := tailshare.Item{Name: name, Dir: info.IsDir()}
			if !info.IsDir() {
				if info.Size() > 1<<40-total {
					return tailshare.ErrFile
				}
				total += info.Size()
				f, err := checkedChild(root, rel, info)
				if err != nil {
					return err
				}
				info, err = f.Stat()
				f.Close()
				if err != nil {
					return err
				}
				item.Open = func() (*os.File, error) { return checkedChild(root, rel, info) }
			}
			items = append(items, item)
		}
		if !info.IsDir() {
			return nil
		}
		d, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer d.Close()
		if got, err := d.Stat(); err != nil || !os.SameFile(info, got) {
			return errors.New("sync directory changed")
		}
		// WalkDir reads an entire directory before invoking its callback.
		for {
			names, err := d.Readdirnames(64)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			for _, child := range names {
				if err := visit(filepath.Join(rel, child), name+"/"+child); err != nil {
					return err
				}
			}
		}
	}
	if err := visit(".", j.source.Name()); err != nil {
		return err
	}
	sort.Slice(items, func(i, k int) bool { return items[i].Name < items[k].Name })
	result := uiMsg{"peer": j.id, "entries": len(items), "bytes": total, "type": "unchanged"}
	if dry {
		names := make([]string, len(items))
		for i, item := range items {
			names[i] = item.Name
		}
		result["type"], result["paths"] = "preview", names
	} else {
		if len(items) > 0 {
			if err := send(items); err != nil {
				return err
			}
			result["type"] = "delivered"
		}
		// Forget vanished entries locally so a later reappearance is sent again.
		if state != "" && (len(items) > 0 || len(old) != len(next)) {
			if err := writeSyncIndex(state, next); err != nil {
				return fmt.Errorf("sync checkpoint failed, repeat may duplicate files: %w", err)
			}
		}
	}
	return operationResult(out, result)
}
