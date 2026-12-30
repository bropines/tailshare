package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bropines/tailshare"
	"tailscale.com/client/local"
)

type outboxPeer struct {
	ID  string `json:"id"`
	Pin string `json:"pin"`
}
type outboxItem struct {
	ID        string     `json:"id"`
	Recipient outboxPeer `json:"recipient"`
	Sender    string     `json:"sender"`
	Path      string     `json:"path"`
	Size      int64      `json:"size"`
	Digest    string     `json:"sha256"`
	Due       time.Time  `json:"due"`
	Attempts  int        `json:"attempts"`
	State     string     `json:"state"`
}
type outbox struct {
	Profile string                  `json:"profile"`
	Groups  map[string][]outboxPeer `json:"groups"`
	Items   []outboxItem            `json:"items"`
	dir     string
	lock    *os.File
}

func openOutbox(dir, profile string) (*outbox, error) {
	lock, err := os.OpenFile(filepath.Join(dir, "outbox.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if tryLockInbox(lock) != nil {
		lock.Close()
		return nil, tailshare.ErrBusy
	}
	// Only one worker owns this private scratch file. Recover after a crash.
	if err := os.Remove(filepath.Join(dir, ".outbox-snapshot")); err != nil && !errors.Is(err, os.ErrNotExist) {
		lock.Close()
		return nil, err
	}
	q := &outbox{dir: dir, lock: lock}
	data, err := os.ReadFile(filepath.Join(dir, "outbox.json"))
	if errors.Is(err, os.ErrNotExist) {
		q.Profile = profile
		q.Groups = make(map[string][]outboxPeer)
		return q, nil
	}
	if err == nil {
		if json.Unmarshal(data, q) != nil || q.Profile != profile || q.Groups == nil {
			err = errors.New("invalid outbox or mismatched profile")
		}
	}
	if err != nil {
		lock.Close()
		return nil, err
	}
	return q, nil
}

func (q *outbox) save() error {
	f, err := os.CreateTemp(q.dir, ".outbox-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(q); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(q.dir, "outbox.json"))
}

func runOutbox(ctx context.Context, args []string) error {
	return outboxCLI(ctx, &local.Client{}, args, os.Stdout)
}
func outboxCLI(ctx context.Context, api localAPI, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	var n network
	if args[0] == "--profile" {
		if len(args) < 3 || !validPin(args[1]) || args[2] == "run" {
			return errUsage
		}
		n.profile = args[1]
		args = args[2:]
	} else {

		init, cancel := context.WithTimeout(ctx, 5*time.Second)
		st, err := api.Status(init)
		cancel()
		if err != nil {
			return err
		}
		profile, ip, err := current(st)
		if err != nil {
			return err
		}
		n = network{api, profile, ip}
	}
	dir, err := configDir(n.profile)
	if err != nil {
		return err
	}
	q, err := openOutbox(dir, n.profile)
	if err != nil {
		return err
	}
	defer q.lock.Close()
	if args[0] == "run" && len(args) == 1 {
		err = q.process(ctx, func(ctx context.Context, j outboxItem) error { return q.deliver(ctx, n, j) })
	} else if args[0] != "list" || len(args) != 1 {
		err = q.edit(ctx, args)
		if err == nil {
			err = q.save()
		}
	}
	if err != nil {
		return err
	}
	return operationResult(out, q)
}

func (q *outbox) edit(ctx context.Context, args []string) error {
	switch args[0] {
	case "remove", "retry":
		if len(args) != 2 {
			return errUsage
		}
		for i, item := range q.Items {
			if item.ID == args[1] {
				if args[0] == "remove" {
					q.Items = slices.Delete(q.Items, i, i+1)
				} else {
					q.Items[i].State = "pending"
					q.Items[i].Attempts = 0
					q.Items[i].Due = time.Now().UTC()
				}
				return nil
			}
		}
		return errors.New("unknown outbox item")
	case "ungroup":
		if len(args) != 2 || q.Groups[args[1]] == nil {
			return errUsage
		}
		delete(q.Groups, args[1])
		return nil
	case "group":
		if len(args) < 3 || len(args) > 34 || !portablePart(args[1]) || strings.HasPrefix(args[1], "@") {
			return errUsage
		}
		pins, err := openPins(q.dir)
		if err != nil {
			return err
		}
		var members []outboxPeer
		for _, id := range args[2:] {
			p := outboxPeer{id, pins.get(id)}
			if p.Pin == "" || slices.Contains(members, p) {
				return tailshare.ErrUntrusted
			}
			members = append(members, p)
		}
		q.Groups[args[1]] = members
		return nil
	case "add":
		due := time.Now().UTC()
		if len(args) == 5 && args[1] == "--at" {
			t, err := time.Parse(time.RFC3339, args[2])
			if err != nil {
				return errUsage
			}
			due = t.UTC()
			args = args[2:]
		}
		if len(args) != 3 || args[2] == "" || args[2] == "-" || !utf8.ValidString(args[2]) || !portablePart(filepath.Base(args[2])) {
			return errUsage
		}
		return q.add(ctx, args[1], args[2], due)
	}
	return errUsage
}

func (q *outbox) add(ctx context.Context, target, path string, due time.Time) error {
	pins, err := openPins(q.dir)
	if err != nil {
		return err
	}
	recipients := []outboxPeer{{target, pins.get(target)}}
	if name, ok := strings.CutPrefix(target, "@"); ok {
		recipients = q.Groups[name]
		if len(recipients) == 0 {
			return errors.New("unknown group")
		}
	}
	if len(q.Items)+len(recipients) > 256 {
		return errors.New("outbox full")
	}
	for _, p := range recipients {
		if p.Pin == "" || pins.get(p.ID) != p.Pin {
			return tailshare.ErrUntrusted
		}
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(q.dir, "identity.pem"))
	if err != nil {
		return err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	digest, size, err := outboxHash(ctx, path, io.Discard, 1<<40)
	if err != nil {
		return err
	}
	for _, p := range recipients {
		q.Items = append(q.Items, outboxItem{ID: rand.Text(), Recipient: p, Sender: tailshare.Fingerprint(cert), Path: path, Size: size, Digest: digest, Due: due, State: "pending"})
	}
	return nil
}

func outboxHash(ctx context.Context, path string, dst io.Writer, limit int64) (string, int64, error) {
	f, st, err := openChecked(path, nil)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	if st.Size() > limit {
		return "", 0, tailshare.ErrFile
	}
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(contextReader{ctx, f}, st.Size()+1))
	if err != nil {
		return "", 0, err
	}
	if size != st.Size() {
		return "", 0, tailshare.ErrFile
	}
	return fmt.Sprintf("%x", h.Sum(nil)), size, nil
}

// Save before sending. A crash with uncertain delivery requires manual retry.
func (q *outbox) process(ctx context.Context, send func(context.Context, outboxItem) error) error {
	for i := 0; i < len(q.Items); {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		item := &q.Items[i]
		if item.State != "pending" || time.Now().Before(item.Due) {
			i++
			continue
		}
		item.State = "uncertain"
		item.Attempts++
		if err := q.save(); err != nil {
			return err
		}
		err := send(ctx, *item)
		if err == nil {
			q.Items = slices.Delete(q.Items, i, i+1)
		} else {
			switch {
			case errors.Is(err, tailshare.ErrRejected):
				item.State = "rejected"
			case errors.Is(err, tailshare.ErrUntrusted):
				item.State = "untrusted"
			case errors.Is(err, tailshare.ErrFile):
				item.State = "source"
			case ctx.Err() != nil:
				return ctx.Err()
			case item.Attempts >= 8 || errors.Is(err, tailshare.ErrProtocol):
				item.State = "failed"
			default:
				item.State = "pending"
				item.Due = time.Now().UTC().Add(time.Minute << min(item.Attempts-1, 6))
			}
			i++
		}
		if err := q.save(); err != nil {
			return err
		}
	}
	return nil
}

func (q *outbox) deliver(ctx context.Context, n network, j outboxItem) error {
	p := j.Recipient
	pin := func(id string) string {
		pins, err := openPins(q.dir)
		if err != nil || p.ID != id || pins.get(id) != p.Pin {
			return ""
		}
		return p.Pin
	}
	if pin(p.ID) == "" {
		return tailshare.ErrUntrusted
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(q.dir, "identity.pem"))
	if err != nil {
		return err
	}
	if tailshare.Fingerprint(cert) != j.Sender {
		return tailshare.ErrUntrusted
	}
	st, err := n.status(ctx)
	if err != nil {
		return err
	}
	remote, err := peer(st, p.ID)
	if err != nil {
		return tailshare.ErrUntrusted
	}
	if !remote.Online {
		return errors.New("peer offline")
	}
	prefs, err := loadSettings(q.dir)
	if err != nil {
		return err
	}
	e, err := tailshare.New(tailshare.Config{Authorize: profileACL(q.dir), Certificate: cert, Pin: pin, Identify: n.identify, Dial: n.dial, ValidateReuse: n.validateReuse, BytesPerSecond: prefs.Rate, Compression: prefs.Compression, LowPower: prefs.Eco, MaxStreams: prefs.Streams, Event: func(tailshare.Event) {}})
	if err != nil {
		return err
	}
	defer e.Close()
	return q.withSnapshot(ctx, j, func(f *os.File) error {
		sendCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		defer cancel()
		return e.SendSnapshot(sendCtx, p.ID, f, filepath.Base(j.Path), "", j.Digest)
	})
}

// Use the verified bytes even if another program modifies the original in place.
func (q *outbox) withSnapshot(ctx context.Context, j outboxItem, send func(*os.File) error) error {
	f, err := os.OpenFile(filepath.Join(q.dir, ".outbox-snapshot"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	digest, size, err := outboxHash(ctx, j.Path, f, j.Size)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || size != j.Size || digest != j.Digest {
		return tailshare.ErrFile
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return send(f)
}
