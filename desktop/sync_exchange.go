package main

import (
	"context"
	"crypto/sha256"

	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bropines/tailshare"
)

func syncCommand(ctx context.Context, api localAPI, args []string, out, diag io.Writer) error {
	fs := flag.NewFlagSet("sync "+args[0], flag.ContinueOnError)
	var conditions syncConditions
	if args[0] == "exchange" {
		conditions.flags(fs)
	}
	var peer, share, version string
	var accept, listen, del bool
	var limit int64
	var timeout time.Duration
	if args[0] == "restore" {
		fs.StringVar(&version, "version", "", "version ID")
	}
	if args[0] == "exchange" {
		fs.StringVar(&peer, "peer", "", "verified ID")
		fs.StringVar(&share, "share", "", "common share name")
		fs.BoolVar(&listen, "listen", false, "receive first")
		fs.BoolVar(&accept, "accept", false, "allow one exchange")
		fs.BoolVar(&del, "delete", false, "propagate deletions to trash if both agree")
		fs.Int64Var(&limit, "max-bytes", -1, "maximum incoming changes")
		fs.DurationVar(&timeout, "timeout", 30*time.Minute, "operation deadline")
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 1 {
		return errUsage
	}
	if args[0] == "restore" && !syncHash(version) || args[0] == "exchange" && (!accept || peer == "" || strings.TrimSpace(peer) != peer || strings.HasPrefix(peer, "lan:") || !portablePart(share) || limit < 0 || limit > 1<<40 || timeout <= 0) {
		return errUsage
	}
	j, err := makeFolderJob(peer, fs.Arg(0))
	if err != nil {
		return err
	}
	dir, err := configDir(fmt.Sprintf("sync-%x", sha256.Sum256([]byte(j.value))))
	if err != nil {
		return err
	}
	lock, err := lockInbox(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if args[0] != "exchange" {
		v, err := syncHistory(dir, version, out)
		if err != nil || version == "" {
			return err
		}
		current, err := scanSync(ctx, j, dir)
		if err != nil {
			return err
		}
		next := maps.Clone(current)
		next[v.Name] = v.File
		if err := applySync(ctx, j, dir, current, next, map[string]string{v.File.SHA: filepath.Join(dir, v.ID+".blob")}, v.File.Bytes); err != nil {
			return err
		}
		return operationResult(out, v)
	}
	ctx, unwatch, err := conditions.watch(ctx)
	if err != nil {
		return err
	}
	defer unwatch()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	n, _, err := (cliOptions{id: peer}).route(ctx, api)
	if err != nil {
		return err
	}
	profile, err := configDir(n.profile)
	if err != nil {
		return err
	}
	pins, err := openPins(profile)
	if err != nil {
		return err
	}
	pin := pins.get(peer)
	if pin == "" {
		return tailshare.ErrUntrusted
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(profile, "identity.pem"))
	if err != nil {
		return err
	}
	prefs, err := loadSettings(profile)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, "exchange-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	cfg := tailshare.Config{Authorize: profileACL(profile), Certificate: cert, Identify: n.identify, Dial: n.dial, ValidateReuse: n.validateReuse, ReceiveDir: tmp, MarkFile: markDownload, MaxInboxBytes: prefs.Quota, BytesPerSecond: prefs.Rate, Compression: prefs.Compression, LowPower: prefs.Eco, MaxStreams: prefs.Streams,
		Pin: func(id string) string {
			p, err := openPins(profile)
			if err != nil || id != peer || p.get(id) != pin {
				return ""
			}
			return pin
		}}
	key := sha256.Sum256([]byte(n.profile + "\x00" + peer + "\x00" + pin + "\x00" + share))
	state := filepath.Join(dir, fmt.Sprintf("%x.index", key))
	return exchangeSync(ctx, cfg, func(cfg tailshare.Config) (net.Listener, *tailshare.Engine, error) {
		return listenAndOpen(n, nil, net.Listen, cfg)
	}, j, dir, state, share, listen, del, limit, out, diag)
}

type syncSession struct {
	ctx     context.Context
	engine  *tailshare.Engine
	peer    string
	listen  bool
	events  chan tailshare.Event
	replies chan struct{}
}

func (s *syncSession) round(send func() error, receive func() error) error {
	if s.listen {
		send, receive = receive, send
	}
	if err := send(); err != nil {
		return err
	}
	return receive()
}

func (s *syncSession) receive(kind, name string, limit int64) (tailshare.Event, error) {
	var accepted string
	for {
		select {
		case <-s.ctx.Done():
			return tailshare.Event{}, s.ctx.Err()
		case ev := <-s.events:
			if ev.Type == "offer" {
				if accepted != "" || ev.PeerID != s.peer || ev.Kind != kind || name != "" && ev.Name != name || ev.Total < 0 || ev.Total > limit || kind == "batch" && ev.Total != limit {
					_ = s.engine.Reject(ev.ID)
					return ev, tailshare.ErrRejected
				}
				if err := s.engine.Accept(ev.ID); err != nil {
					return ev, err
				}
				accepted = ev.ID
				continue
			}
			if accepted == "" || ev.ID != accepted {
				continue
			}
			if ev.Type != "received" {
				return ev, tailshare.ErrProtocol
			}
			select {
			case <-s.ctx.Done():
				return ev, s.ctx.Err()
			case <-s.replies:
				return ev, nil
			}
		}
	}
}

func exchangeSync(ctx context.Context, cfg tailshare.Config, open func(tailshare.Config) (net.Listener, *tailshare.Engine, error), j job, dir, state, share string, listen, del bool, limit int64, out, diag io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	mine, err := scanSync(ctx, j, dir)
	if err != nil {
		return err
	}
	base := syncTree{}
	if err := syncRead(state, &base); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := base.validate(); err != nil {
		return err
	}
	local := syncManifest{Share: share, Base: base.digest(), Limit: limit, Delete: del, Files: mine}
	manifest := filepath.Join(filepath.Dir(cfg.ReceiveDir), "manifest-"+syncID())
	if err := writeSyncIndex(manifest, local); err != nil {
		return err
	}
	defer os.Remove(manifest)
	s := syncSession{ctx: ctx, peer: j.id, listen: listen, events: make(chan tailshare.Event, 32), replies: make(chan struct{}, 4)}
	cfg.Event = func(ev tailshare.Event) {
		if ev.Outgoing || ev.Type == "progress" || ev.Type == "hashing" {
			return
		}
		select {
		case s.events <- ev:
		default:
			cancel()
		}
	}
	cfg.OnDelivered = func(id string) {
		if id == j.id {
			select {
			case s.replies <- struct{}{}:
			default:
			}
		}
	}
	l, e, err := open(cfg)
	if err != nil {
		return err
	}
	defer l.Close()
	defer e.Close()
	s.engine = e
	go func() { _ = e.Serve(l); cancel() }()
	if listen {
		if _, err := fmt.Fprintln(diag, "TailShare: listening / Готово к приёму"); err != nil {
			return err
		}
	}
	var remote syncManifest
	const fileName = "tailshare-sync-v1.json"
	err = s.round(func() error {
		f, err := os.Open(manifest)
		if err != nil {
			return err
		}
		defer f.Close()
		return e.SendOpenFilePrehashed(ctx, j.id, f, fileName, "application/json")
	}, func() error {
		ev, err := s.receive("file", fileName, 12<<20)
		if err != nil {
			return err
		}
		if err := syncRead(ev.Path, &remote); err != nil {
			return err
		}
		if remote.Share != share || remote.Files.validate() != nil {
			return tailshare.ErrProtocol
		}
		return nil
	})
	if err != nil {
		return err
	}
	p, err := mergeSync(local, remote, base)
	if err != nil {
		return err
	}
	send, sent, err := syncMissing(remote.Files, mine, p.Result)
	if err != nil {
		return err
	}
	recv, received, err := syncMissing(mine, remote.Files, p.Result)
	if err != nil {
		return err
	}
	if !syncFits(mine, p.Result, limit) || !syncFits(remote.Files, p.Result, remote.Limit) {
		return errors.New("sync exceeds --max-bytes")
	}
	blobs := map[string]string{}
	err = s.round(func() error {
		if len(send) == 0 {
			return nil
		}
		root, err := os.OpenRoot(j.value)
		if err != nil {
			return err
		}
		defer root.Close()
		if st, err := root.Stat("."); err != nil || !os.SameFile(st, j.source) {
			return tailshare.ErrFile
		}
		stage, err := os.MkdirTemp(dir, "outgoing-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		items, err := stageSyncSend(ctx, root, stage, mine, send)
		if err != nil {
			return err
		}
		return e.SendBatch(ctx, j.id, items)
	}, func() error {
		if len(recv) == 0 {
			return nil
		}
		ev, err := s.receive("batch", "", received)
		if err != nil {
			return err
		}
		for hash := range recv {
			blobs[hash] = filepath.Join(ev.Path, hash)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if cfg.Pin(j.id) == "" {
		return tailshare.ErrUntrusted
	}
	if err := applySync(ctx, j, dir, mine, p.Result, blobs, limit); err != nil {
		return err
	}
	actual, err := scanSync(ctx, j, dir)
	if err != nil {
		return err
	}
	if !maps.Equal(actual, p.Result) {
		return errors.New("folder changed during sync, repeat exchange")
	}
	ack := "tailshare-sync-v1 " + actual.digest()
	err = s.round(func() error { return e.SendText(ctx, j.id, ack) }, func() error {
		ev, err := s.receive("text", "", int64(len(ack)))
		if err != nil {
			return err
		}
		if ev.Text != ack {
			return tailshare.ErrProtocol
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := writeSyncIndex(state, actual); err != nil {
		return err
	}
	return operationResult(out, uiMsg{"type": "synced", "peer": j.id, "files": len(actual), "sent": sent, "received": received, "conflicts": p.Conflicts})
}

// SendBatch may reopen each item repeatedly. Snapshot only missing blobs in
// a private staging directory and verify them against the exchanged manifest.
func stageSyncSend(ctx context.Context, root *os.Root, stage string, mine syncTree, send map[string]string) ([]tailshare.Item, error) {
	items := make([]tailshare.Item, 0, len(send))
	for hash, name := range send {
		want := mine[name]
		if want.SHA != hash || !syncHash(hash) {
			return nil, tailshare.ErrFile
		}
		src, err := syncOpen(root, name)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(stage, hash)
		dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			err = syncSave(ctx, src, dst, want)
		}
		src.Close()
		if err != nil {
			return nil, err
		}
		items = append(items, tailshare.Item{Name: hash, Path: path})
	}
	return items, nil
}
