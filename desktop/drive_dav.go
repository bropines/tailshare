package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/bropines/tailshare"
	"golang.org/x/net/netutil"
)

// This bridge exposes a fixed catalog, never paths on the local filesystem.
// The opaque prefix grants local read access until the bridge stops.
type catalogDAV struct {
	host, prefix string
	rows         map[string]tailshare.DriveEntry
	open         func(context.Context, string) (driveStream, func(), error)
}

func newCatalogDAV(host, prefix string, rows []tailshare.DriveEntry) *catalogDAV {
	h := &catalogDAV{host: host, prefix: prefix, rows: map[string]tailshare.DriveEntry{"": {Dir: true}}}
	for _, r := range rows {
		h.rows[r.Name] = r
		for parent := path.Dir(r.Name); parent != "." && parent != "/"; parent = path.Dir(parent) {
			h.rows[parent] = tailshare.DriveEntry{Name: parent, Dir: true}
		}
	}
	return h
}

func (h *catalogDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	addr, _, err := net.SplitHostPort(r.RemoteAddr)
	raw := r.URL.EscapedPath()
	if err != nil || !net.ParseIP(addr).IsLoopback() || r.Host != h.host || r.URL.RawQuery != "" || r.URL.IsAbs() || len(raw) < len(h.prefix) || subtle.ConstantTimeCompare([]byte(raw[:len(h.prefix)]), []byte(h.prefix)) != 1 {
		w.WriteHeader(404)
		return
	}
	for k := range r.Header {
		if k == "Origin" || k == "Referer" || strings.HasPrefix(k, "Sec-Fetch-") {
			w.WriteHeader(403)
			return
		}
	}
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, h.prefix), "/")
	entry, exists := h.rows[name]
	if !exists {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("DAV", "1")
	w.Header().Set("Allow", "OPTIONS, PROPFIND, HEAD, GET")
	switch r.Method {
	case "OPTIONS":
		w.WriteHeader(200)
	case "PROPFIND":
		depth := r.Header.Get("Depth")
		if depth != "0" && depth != "1" {
			w.WriteHeader(403)
			return
		}
		if n, err := io.Copy(io.Discard, io.LimitReader(r.Body, 16385)); err != nil || n > 16384 {
			w.WriteHeader(413)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(207)
		io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
		h.prop(w, entry)
		if depth == "1" && entry.Dir {
			for key, item := range h.rows {
				if key != "" && path.Dir("/"+key) == "/"+name {
					h.prop(w, item)
				}
			}
		}
		io.WriteString(w, "</D:multistatus>")
	case "GET", "HEAD":
		if entry.Dir {
			w.WriteHeader(405)
			return
		}
		reader, closeReader, err := h.open(r.Context(), entry.ID)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer closeReader()
		if reader.Size() != entry.Size {
			w.WriteHeader(502)
			return
		}
		w.Header().Set("ETag", `"`+entry.ID+`"`)
		driveStreamHandler{reader, h.host, raw}.ServeHTTP(w, r)
	default:
		w.WriteHeader(405)
	}
}
func (h *catalogDAV) prop(w io.Writer, item tailshare.DriveEntry) {
	href := h.prefix + item.Name
	if item.Dir && item.Name != "" {
		href += "/"
	}
	io.WriteString(w, "<D:response><D:href>")
	xml.EscapeText(w, []byte((&url.URL{Path: href}).EscapedPath()))
	io.WriteString(w, "</D:href><D:propstat><D:prop><D:displayname>")
	if item.Name != "" {
		xml.EscapeText(w, []byte(path.Base(item.Name)))
	}
	io.WriteString(w, "</D:displayname>")
	if item.Dir {
		io.WriteString(w, "<D:resourcetype><D:collection/></D:resourcetype>")
	} else {
		fmt.Fprintf(w, "<D:resourcetype/><D:getcontentlength>%d</D:getcontentlength><D:getetag>&quot;%s&quot;</D:getetag><D:getcontenttype>application/octet-stream</D:getcontenttype>", item.Size, item.ID)
	}
	io.WriteString(w, "</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
}

func serveCatalog(ctx context.Context, e *tailshare.Engine, id, dir string, prefs settings, rows []tailshare.DriveEntry, ttl time.Duration, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, ttl)
	defer cancel()
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	cfg := prefs.cache(dir)
	release, err := cacheLease(dir, cfg.DiskBytes > 0)
	if err != nil {
		return err
	}
	defer release()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	h := newCatalogDAV(ln.Addr().String(), "/"+base64.RawURLEncoding.EncodeToString(token[:])+"/", rows)
	// Serialize content reads to hold one cache lease per snapshot and one RAM budget.
	gate := make(chan struct{}, 1)
	var previous string
	var reader *tailshare.SmartReader
	var checked time.Time
	defer func() {
		if reader != nil {
			reader.Close()
		}
	}()
	h.open = func(req context.Context, key string) (driveStream, func(), error) {
		select {
		case gate <- struct{}{}:
		case <-req.Done():
			return nil, nil, req.Err()
		}
		// Keep at most one reader across adjacent range requests. Check the
		// remote index again after two seconds, even on a local cache hit.
		releaseRead := func() { <-gate }
		if reader != nil && previous == key && time.Since(checked) < 2*time.Second {
			return reader, releaseRead, nil
		}
		if reader != nil {
			reader.Close()
			reader = nil
		}
		src, err := e.OpenDrive(req, key, id)
		if err == nil {
			reader, err = src.SmartReader(ctx, cfg)
		}
		if err != nil {
			releaseRead()
			return nil, nil, err
		}
		checked = time.Now()
		previous = key
		return reader, releaseRead, nil
	}
	srv := &http.Server{Handler: h, BaseContext: func(net.Listener) context.Context { return ctx }, ReadTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, WriteTimeout: ttl, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	defer srv.Close()
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	if err := json.NewEncoder(out).Encode(uiMsg{"url": "http://" + h.host + h.prefix, "ttl": ttl.String()}); err != nil {
		return err
	}
	err = srv.Serve(netutil.LimitListener(ln, 4))
	cancel()
	srv.Close()
	gate <- struct{}{}
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
