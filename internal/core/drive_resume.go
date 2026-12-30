package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

const (
	driveResumePath  = "/v7/drive-resume"
	driveDiscardPath = "/v7/drive-discard"
	driveAppendPath  = "/v7/drive-append"
)

// WriteDriveResumable uses a fresh approval and a verified Partial v2
// prefix on each call. Call again after transport failure with the same
// source and version. Never blindly retry ErrDriveUncertain.
func (e *Engine) WriteDriveResumable(ctx context.Context, peer, share, name, previous string, f *os.File) (string, error) {
	return e.writeDrive(ctx, peer, share, name, previous, f, true, false)
}

// DiscardDriveUpload asks the receiver to remove this source's idle
// partial after approval. It cannot remove a published file.
func (e *Engine) DiscardDriveUpload(ctx context.Context, peer, share, name, previous string, f *os.File) error {
	_, err := e.writeDrive(ctx, peer, share, name, previous, f, true, true)
	return err
}

func driveNumber(h http.Header, key string) int64 {
	s := h.Get(key)
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || len(h.Values(key)) != 1 || strconv.FormatInt(n, 10) != s {
		return -1
	}
	return n
}

// A large prefix can take minutes to hash on a slow disk. Keep the
// transfer idle timeout short, but budget verification at 8 MiB/s.
func drivePrefixWait(size int64) time.Duration {
	return min(24*time.Hour, writeIdle+time.Duration(size/(8<<20))*time.Second)
}

// The resume key is a cheap hint, never a proof of file identity. Both
// endpoints hash the retained bytes independently before skipping them.
func (e *Engine) prepareDriveResume(ctx context.Context, c net.Conn, o DriveWriteOffer, f *os.File, info os.FileInfo, h hash.Hash, discard bool) (int64, error) {
	version := digest([]byte(fmt.Sprintf("%s\x00%d\x00%d", o.Name, o.Size, info.ModTime().UnixNano())))
	enc := base64.RawURLEncoding.EncodeToString
	prev := o.Previous
	if prev == "" {
		prev = "new"
	}
	path := driveResumePath
	if discard {
		path = driveDiscardPath
	}
	if _, err := fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: tailshare\r\nTailShare-Share: %s\r\nTailShare-Name: %s\r\nTailShare-Previous: %s\r\nTailShare-Size: %d\r\nTailShare-Version: %s\r\nContent-Length: 0\r\n\r\n", path, enc([]byte(o.Share)), enc([]byte(o.Name)), prev, o.Size, version); err != nil {
		return 0, err
	}
	c.SetReadDeadline(time.Now().Add(drivePrefixWait(o.Size)))
	br := bufio.NewReader(io.LimitReader(c, 8192))
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		return 0, err
	}
	if discard && res.StatusCode == 204 {
		return 0, nil
	}
	if res.StatusCode != 200 || discard {
		return 0, writeResponseError(res.StatusCode)
	}
	offset := driveNumber(res.Header, "TailShare-Offset")
	prefix := res.Header.Get("TailShare-Prefix")
	if br.Buffered() != 0 || res.ContentLength != 0 || offset < 0 || offset > o.Size || offset != o.Size && offset%chunkSize != 0 || len(res.Header.Values("TailShare-Prefix")) != 1 || !validDigest(prefix) {
		return 0, ErrProtocol
	}
	if err = e.hashReader(ctx, io.NewSectionReader(f, 0, offset), h); err != nil {
		return 0, err
	}
	if hex.EncodeToString(h.Sum(nil)) != prefix {
		offset = 0
		h.Reset()
	}
	if !e.writeAllowed(ctx, o, true) {
		return 0, ErrRejected
	}
	c.SetDeadline(time.Now().Add(writeIdle))
	_, err = fmt.Fprintf(c, "PUT %s HTTP/1.1\r\nHost: tailshare\r\nTailShare-Offset: %d\r\nContent-Length: %d\r\nExpect: 100-continue\r\nConnection: close\r\n\r\n", driveAppendPath, offset, o.Size-offset+64)
	return offset, err
}

func (e *Engine) receiveDriveResume(c net.Conn, g *writeGrant, root *os.Root, o DriveWriteOffer, version string) (string, error) {
	p, err := e.openDriveResume(g.ctx, g, o, version)
	if err != nil {
		return "", err
	}
	discard := false
	defer func() {
		if p != nil {
			p.Close(discard)
		}
	}()
	if !e.writeAllowed(g.ctx, o, false) {
		return "", ErrRejected
	}
	c.SetDeadline(time.Now().Add(writeIdle))
	if _, err = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nTailShare-Offset: %d\r\nTailShare-Prefix: %s\r\n\r\n", p.Offset, p.PrefixSHA); err != nil {
		return "", err
	}
	c.SetReadDeadline(time.Now().Add(drivePrefixWait(p.Offset)))
	lim := &io.LimitedReader{R: c, N: 8192}
	br := bufio.NewReader(lim)
	req, err := http.ReadRequest(br)
	if err != nil {
		return "", err
	}
	offset := driveNumber(req.Header, "TailShare-Offset")
	if req.Method != "PUT" || req.RequestURI != driveAppendPath || req.Host != "tailshare" || len(req.TransferEncoding) > 0 || req.Header.Get("Expect") != "100-continue" || offset != 0 && offset != p.Offset || req.ContentLength != o.Size-offset+64 {
		return "", ErrProtocol
	}
	if !e.writeAllowed(g.ctx, o, false) {
		return "", ErrRejected
	}
	if offset != p.Offset {
		if err = p.Close(true); err != nil {
			return "", err
		}
		p, err = e.openDriveResume(g.ctx, g, o, version)
		if err != nil {
			return "", err
		}
		if p.Offset != 0 {
			return "", ErrBusy
		}
	}
	lim.N = req.ContentLength
	c.SetDeadline(time.Now().Add(writeIdle))
	if _, err = io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n"); err != nil {
		return "", err
	}
	buf := buffers.Get().(*[128 << 10]byte)
	err = e.copyDriveBytes(g.ctx, c, req.Body, p, o, false, o.Size-offset, buf[:])
	releaseBuffer(buf)
	if err != nil {
		return "", err
	}
	var expected [64]byte
	if _, err = io.ReadFull(req.Body, expected[:]); err != nil {
		return "", err
	}
	if !validDigest(string(expected[:])) {
		return "", ErrFile
	}
	// Copy to the private commit stage. A different filesystem may host the
	// partial, and MarkFile must never modify an independently resumable copy.
	body := io.MultiReader(io.NewSectionReader(p.File, 0, o.Size), bytes.NewReader(expected[:]))
	sum, err := e.installDriveWrite(c, body, g, root, o)
	discard = err == nil
	return sum, err
}
