package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
)

type peerRow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Online   bool   `json:"online"`
	Pinned   bool   `json:"pinned"`
	Conflict bool   `json:"conflict,omitempty"`
}

// inspectProfile never binds the receive port or adds trust.
func inspectProfile(ctx context.Context, api localAPI, command string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ip := fs.String("lan", "", "")
	var qr, key string
	var clearIdle bool
	if command == "partials" {
		fs.StringVar(&key, "discard", "", "")
		fs.BoolVar(&clearIdle, "clear", false, "")
	}
	if command == "whoami" {
		fs.StringVar(&qr, "qr", "", "")
	}
	if fs.Parse(args) != nil || fs.NArg() != 0 {
		return errUsage
	}
	blank := false
	fs.Visit(func(f *flag.Flag) {
		if strings.TrimSpace(f.Value.String()) == "" {
			blank = true
		}
	})
	if blank || clearIdle && key != "" {
		return errUsage
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var profile, id string
	var adapter *lan.Adapter
	var err error
	rows := []peerRow{}
	if *ip != "" {
		adapter, err = lan.Open(*ip)
		if err != nil {
			return err
		}
		profile, id = lanProfile(*ip), adapter.ID()
	} else {
		status, err := api.Status(ctx)
		if err != nil {
			return err
		}
		key, _, err := current(status)
		if err != nil {
			return err
		}
		profile, id = key, string(status.Self.ID)
		for _, p := range status.Peer {
			if p == nil || p.ID == "" || p.Expired || p.ID == status.Self.ID {
				continue
			}
			if _, err := primaryIP(p); err != nil {
				continue
			}
			rows = append(rows, peerRow{ID: string(p.ID), Name: p.HostName, Online: p.Online})
		}
	}
	dir, err := configDir(profile)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	if command == "partials" {
		guard, err := lockInbox(dir)
		if err != nil {
			return err
		}
		defer guard.Close()
		inbox := filepath.Join(dir, "inbox")
		if clearIdle {
			n, err := tailshare.ClearPartials(inbox)
			if err != nil {
				return err
			}
			return enc.Encode(uiMsg{"type": "cleared", "bytes": n})
		}
		if key != "" {
			if err := tailshare.DiscardPartial(inbox, key); err != nil {
				return err
			}
			return enc.Encode(uiMsg{"type": "discarded", "key": key})
		}
		rows, err := tailshare.ListPartials(inbox)
		if err != nil {
			return err
		}
		return enc.Encode(uiMsg{"type": "partials", "partials": append([]tailshare.Partial{}, rows...)})
	}
	if command == "whoami" {
		cert, err := tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
		if err != nil {
			return err
		}
		fp := tailshare.Fingerprint(cert)
		if qr != "" {
			png, err := pairingPNG(id, fp, *ip)
			if err != nil {
				return err
			}
			f, err := os.OpenFile(qr, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, err = f.Write(png)
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				os.Remove(qr)
				return err
			}
		}
		return enc.Encode(uiMsg{"type": "identity", "id": id, "fp": fp})
	}
	pins, err := openPins(dir)
	if err != nil {
		return err
	}
	if adapter != nil {
		peers, err := adapter.Discover(ctx)
		if err != nil {
			return err
		}
		for _, p := range peers {
			pin := pins.get(p.ID)
			rows = append(rows, peerRow{ID: p.ID, Name: p.Name, Online: true, Conflict: pin != "" && pin != p.Fingerprint})
		}
	}
	for i := range rows {
		rows[i].Pinned = pins.get(rows[i].ID) != ""
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return enc.Encode(uiMsg{"type": "peers", "peers": rows})
}
