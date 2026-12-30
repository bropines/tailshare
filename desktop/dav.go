package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bropines/tailshare"
	"golang.org/x/net/netutil"
)

func serveDriveLocal(ctx context.Context, r *tailshare.RemoteDrive, ttl time.Duration, out io.Writer) error {
	return serveDriveStream(ctx, r, ttl, out)
}

type driveStream interface {
	Size() int64
	WriteRange(context.Context, io.Writer, int64, int64) error
}

func serveDriveStream(ctx context.Context, r driveStream, ttl time.Duration, out io.Writer) error {
	if ttl <= 0 || ttl > 24*time.Hour {
		return errUsage
	}
	ctx, cancel := context.WithTimeout(ctx, ttl)
	defer cancel()
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	path := "/" + base64.RawURLEncoding.EncodeToString(token[:]) + "/stream"
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	host := ln.Addr().String()
	srv := &http.Server{
		Handler:     driveStreamHandler{r, host, path},
		BaseContext: func(net.Listener) context.Context { return ctx },
		ReadTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second,
		WriteTimeout: ttl, MaxHeaderBytes: 8192,
		ErrorLog: log.New(io.Discard, "", 0),
	}
	defer srv.Close()
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	if err := json.NewEncoder(out).Encode(map[string]any{
		"url": "http://" + host + path, "bytes": r.Size(), "ttl": ttl.String(),
	}); err != nil {
		return err
	}
	err = srv.Serve(netutil.LimitListener(ln, 4))
	if err == http.ErrServerClosed && ctx.Err() != nil {
		return nil
	}
	return err
}

type driveStreamHandler struct {
	drive      driveStream
	host, path string
}

func (h driveStreamHandler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	hdr := w.Header()
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Cross-Origin-Resource-Policy", "same-origin")
	hdr.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	addr, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil || !net.ParseIP(addr).IsLoopback() || req.Host != h.host ||
		subtle.ConstantTimeCompare([]byte(req.RequestURI), []byte(h.path)) != 1 ||
		req.ContentLength != 0 || len(req.TransferEncoding) != 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	for key := range req.Header {
		if key == "Origin" || key == "Referer" || strings.HasPrefix(key, "Sec-Fetch-") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	if req.Method != "GET" && req.Method != "HEAD" {
		hdr.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	size := h.drive.Size()
	start, length, status := int64(0), size, http.StatusOK
	hdr.Set("Accept-Ranges", "bytes")
	validators := req.Header.Values("If-Range")
	canRange := len(validators) == 0 || (len(validators) == 1 && validators[0] != "" && validators[0] == hdr.Get("ETag"))
	if ranges := req.Header.Values("Range"); len(ranges) != 0 && canRange {
		var ok bool
		start, length, ok = driveRange(ranges[0], size)
		if len(ranges) != 1 || !ok {
			hdr.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		status = http.StatusPartialContent
		hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, size))
	}
	hdr.Set("Content-Type", "application/octet-stream")
	hdr.Set("Content-Disposition", "attachment")
	hdr.Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(status)
	if req.Method == "GET" && length > 0 {
		// Abort on verification or transport failure. Never append an error
		// message to a partially delivered binary response.
		if h.drive.WriteRange(req.Context(), driveStreamWriter{w}, start, length) != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

type driveStreamWriter struct{ http.ResponseWriter }

func (w driveStreamWriter) Write(b []byte) (int, error) {
	// Bound a stalled player independently of total playback time.
	ctl := http.NewResponseController(w.ResponseWriter)
	ctl.SetWriteDeadline(time.Now().Add(30 * time.Second))
	n, err := w.ResponseWriter.Write(b)
	if err == nil {
		err = ctl.Flush()
	}
	return n, err
}

// Only single byte ranges are supported. ParseUint with 63 bits excludes
// signs and keeps inclusive end arithmetic inside the signed file size.
func driveRange(value string, size int64) (int64, int64, bool) {
	spec, ok := strings.CutPrefix(value, "bytes=")
	left, right, found := strings.Cut(spec, "-")
	if !ok || !found || size <= 0 {
		return 0, 0, false
	}
	if left == "" {
		n, err := strconv.ParseUint(right, 10, 63)
		length := min(int64(n), size)
		return size - length, length, err == nil && length > 0
	}
	offset, err := strconv.ParseUint(left, 10, 63)
	start := int64(offset)
	if err != nil || start >= size {
		return 0, 0, false
	}
	if right == "" {
		return start, size - start, true
	}
	end, err := strconv.ParseUint(right, 10, 63)
	last := min(int64(end), size-1)
	return start, last - start + 1, err == nil && last >= start
}
