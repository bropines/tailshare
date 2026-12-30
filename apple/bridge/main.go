// SPDX-License-Identifier: BSD-3-Clause
// Build this package as a C archive for the app and the extension.
package main

// #include <stdlib.h>
import "C"

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
)

type request struct {
	Peer, Address, Pin, Identity string
	Approved                     bool
	Limit, Expires               int64
	Entry                        *ts.DriveEntry
	Destination                  string
}

func (q request) config() (ts.Config, error) {
	addr, err := netip.ParseAddr(q.Address)
	pin, perr := hex.DecodeString(q.Pin)
	if !q.Approved || q.Expires <= time.Now().Unix() || q.Peer == "" || q.Limit <= 0 || q.Limit > 1<<40 ||
		err != nil || addr.Zone() != "" || !(netip.MustParsePrefix("100.64.0.0/10").Contains(addr) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(addr)) ||
		perr != nil || len(pin) != 32 || hex.EncodeToString(pin) != q.Pin {
		return ts.Config{}, ts.ErrUntrusted
	}
	pem, err := os.ReadFile(q.Identity)
	if err != nil {
		return ts.Config{}, err
	}
	cert, err := tls.X509KeyPair(pem, pem)
	if err != nil {
		return ts.Config{}, err
	}
	target := net.JoinHostPort(addr.String(), strconv.Itoa(ts.Port))
	return ts.Config{Certificate: cert, MaxFileSize: q.Limit, MaxStreams: 2,
		Pin: func(peer string) string {
			if peer == q.Peer {
				return q.Pin
			}
			return ""
		},
		Dial: func(ctx context.Context, peer string) (net.Conn, error) {
			if peer != q.Peer {
				return nil, ts.ErrUntrusted
			}
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", target)
		},
		Identify: func(context.Context, net.Conn) (string, error) { return "", ts.ErrUntrusted },
		Event:    func(ts.Event) {},
	}, nil
}

func run(ctx context.Context, q request, cfg ts.Config) ([]byte, error) {
	ctx, cancel := context.WithDeadline(ctx, time.Unix(q.Expires, 0))
	defer cancel()
	engine, err := ts.New(cfg)
	if err != nil {
		return nil, err
	}
	defer engine.Close()
	rows, err := engine.ListDrive(ctx, q.Peer)
	if err != nil {
		return nil, err
	}
	if q.Entry == nil {
		return json.Marshal(rows)
	}
	for _, row := range rows {
		if row.Dir || row != *q.Entry {
			continue
		}
		drive, err := engine.OpenDrive(ctx, row.ID, q.Peer)
		if err != nil {
			return nil, err
		}
		if drive.Size() != row.Size {
			return nil, ts.ErrFile
		}
		// Only the extension supplies this unique staging URL. Never use row.Name.
		f, err := os.OpenFile(q.Destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = drive.Fetch(ctx, f, nil)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			os.Remove(q.Destination)
			return nil, err
		}
		return []byte("ok"), nil
	}
	return nil, ts.ErrUntrusted
}

var jobs sync.Map

//export TSDriveCancel
func TSDriveCancel(key *C.char) {
	if stop, ok := jobs.Load(C.GoString(key)); ok {
		stop.(context.CancelFunc)()
	}
}

//export TSDriveRun
func TSDriveRun(key, input *C.char) *C.char {
	var q request
	if json.Unmarshal([]byte(C.GoString(input)), &q) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	id := C.GoString(key)
	if _, exists := jobs.LoadOrStore(id, cancel); exists {
		return nil
	}
	defer jobs.Delete(id)
	cfg, err := q.config()
	if err != nil {
		return nil
	}
	result, err := run(ctx, q, cfg)
	if err != nil {
		return nil
	}
	return C.CString(string(result))
}

func main() {}
