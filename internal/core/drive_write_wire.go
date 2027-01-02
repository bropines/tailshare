package core

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const driveWritePath = "/v6/drive-write"
const writeIdle = 2 * time.Minute

func writeHeader(h http.Header, key string) string {
	values := h.Values(key)
	if len(values) != 1 {
		return ""
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(values[0])
	if err != nil {
		return ""
	}
	return string(b)
}

func (e *Engine) receiveDriveWrite(c net.Conn, peer, pin string, req *http.Request, lim *io.LimitedReader) {
	respond := func(code int) {
		c.SetWriteDeadline(time.Now().Add(ioTimeout))
		fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nConnection: close\r\nContent-Length: 0\r\n\r\n", code, http.StatusText(code))
	}
	o := DriveWriteOffer{PeerID: peer, Pin: pin, Share: writeHeader(req.Header, "TailShare-Share"), Name: writeHeader(req.Header, "TailShare-Name"), Size: req.ContentLength - 64, Previous: req.Header.Get("TailShare-Previous")}
	resume := req.RequestURI != driveWritePath
	version := req.Header.Get("TailShare-Version")
	if resume {
		o.Size = driveNumber(req.Header, "TailShare-Size")
		o.Discard = req.RequestURI == driveDiscardPath
		if len(req.Header.Values("TailShare-Version")) != 1 || !validDigest(version) {
			respond(400)
			return
		}
	}
	if o.Size < 0 || o.Size > e.cfg.MaxFileSize || !validShare(o.Share) || !writePath(o.Name) || len(req.Header.Values("TailShare-Previous")) != 1 || o.Previous != "new" && !validDigest(o.Previous) {
		respond(400)
		return
	}
	if o.Previous == "new" {
		o.Previous = ""
	}
	e.mu.Lock()
	g := e.writeGrant
	if g == nil || resume && g.ResumeDir == "" || g.ctx.Err() != nil || e.ctx.Err() != nil || peer != g.PeerID || pin != g.Pin || o.Share != g.Share {
		e.mu.Unlock()
		respond(403)
		return
	}
	if e.writeActive {
		e.mu.Unlock()
		respond(409)
		return
	}
	e.writeActive = true
	e.finalizers.Add(1)
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.writeActive = false; e.mu.Unlock(); e.finalizers.Done() }()
	stop := context.AfterFunc(g.ctx, func() { c.Close() })
	defer stop()
	if !e.writeAllowed(g.ctx, o, false) || o.Size > g.Quota {
		respond(403)
		return
	}
	key := dirLockKey(g.Dir)
	if _, loaded := writingDirs.LoadOrStore(key, struct{}{}); loaded {
		respond(409)
		return
	}
	defer writingDirs.Delete(key)
	root, err := os.OpenRoot(g.Dir)
	if err != nil {
		respond(403)
		return
	}
	defer root.Close()
	st, err := root.Stat(".")
	if err != nil || !os.SameFile(st, g.info) || privateDir(g.Dir) != nil {
		respond(403)
		return
	}
	c.SetDeadline(time.Now().Add(writeIdle))
	prompt, cancel := context.WithTimeout(g.ctx, e.cfg.OfferTTL)
	ok := g.Approve(prompt, o) && prompt.Err() == nil
	cancel()
	if !ok || !e.writeAllowed(g.ctx, o, false) {
		respond(403)
		return
	}
	if o.Discard {
		if err := e.discardDriveResume(g.ctx, g, o, version); err != nil {
			respond(409)
		} else {
			respond(204)
		}
		return
	}
	if checkWriteQuota(g.ctx, root, o, g.Quota, "") != nil {
		respond(413)
		return
	}
	// Only check after consent: a conflict reveals destination state. Bound
	// hashing so old senders waiting for 100 Continue won't time out on
	// huge replacements. The commit always checks the version again.
	check, done := context.WithTimeout(g.ctx, writeIdle/8)
	_, conflict := e.writeVersion(check, root, o)
	timedOut := check.Err() == context.DeadlineExceeded
	done()
	if !e.writeAllowed(g.ctx, o, false) {
		respond(403)
		return
	}
	if conflict != nil && !timedOut {
		respond(412)
		return
	}
	var sum string
	if resume {
		sum, err = e.receiveDriveResume(c, g, root, o, version)
	} else {
		lim.N = req.ContentLength
		sum, err = e.stageDriveWrite(c, req.Body, g, root, o)
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrBusy):
			respond(409)
		case errors.Is(err, ErrDriveConflict):
			respond(412)
		case errors.Is(err, ErrRejected):
			respond(403)
		default:
			respond(422)
		}
		return
	}
	syncReceiptDir(filepath.Dir(filepath.Join(g.Dir, filepath.FromSlash(o.Name))))
	c.SetWriteDeadline(time.Now().Add(ioTimeout))
	fmt.Fprintf(c, "HTTP/1.1 201 Created\r\nTailShare-SHA256: %s\r\nConnection: close\r\nContent-Length: 0\r\n\r\n", sum)
}

func (e *Engine) stageDriveWrite(c net.Conn, body io.Reader, g *writeGrant, root *os.Root, o DriveWriteOffer) (string, error) {
	if _, err := io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n"); err != nil {
		return "", err
	}
	return e.installDriveWrite(c, body, g, root, o)
}

func (e *Engine) installDriveWrite(c net.Conn, body io.Reader, g *writeGrant, root *os.Root, o DriveWriteOffer) (string, error) {
	id, err := newID()
	if err != nil {
		return "", err
	}
	stage := ".ts-write-" + id
	f, err := root.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(stage)
	defer f.Close()
	c.SetDeadline(time.Now().Add(writeIdle))
	if err = e.copyDriveWrite(g.ctx, c, body, f, o, false); err != nil {
		return "", err
	}
	var expected [64]byte
	if _, err = io.ReadFull(body, expected[:]); err != nil {
		return "", err
	}
	if !validDigest(string(expected[:])) || f.Sync() != nil {
		return "", ErrFile
	}
	info, err := f.Stat()
	if err != nil || info.Size() != o.Size {
		return "", ErrFile
	}
	if f.Close() != nil {
		return "", ErrFile
	}
	if mark := e.cfg.MarkFile; mark != nil {
		if err = mark(filepath.Join(g.Dir, stage)); err != nil {
			return "", err
		}
	}
	verify, err := root.Open(stage)
	if err != nil {
		return "", err
	}
	// MarkFile can change the timestamp (e.g. NTFS Zone.Identifier).
	marked, err := verify.Stat()
	if err != nil || !marked.Mode().IsRegular() || !os.SameFile(info, marked) || marked.Size() != o.Size {
		verify.Close()
		return "", ErrFile
	}
	info = marked
	sum, err := e.driveHash(g.ctx, verify, info)
	if closeErr := verify.Close(); err != nil || closeErr != nil || sum != string(expected[:]) {
		return "", ErrFile
	}
	if err = e.commitDriveWrite(g, root, o, stage, info); err != nil {
		return "", err
	}
	return sum, nil
}

func (e *Engine) copyDriveWrite(ctx context.Context, c net.Conn, in io.Reader, out io.Writer, o DriveWriteOffer, sending bool) error {
	buf := buffers.Get().(*[128 << 10]byte)
	defer releaseBuffer(buf)
	return e.copyDriveBytes(ctx, c, in, out, o, sending, o.Size, buf[:])
}

func (e *Engine) copyDriveBytes(ctx context.Context, c net.Conn, in io.Reader, out io.Writer, o DriveWriteOffer, sending bool, left int64, buf []byte) error {
	for left > 0 {
		if !e.writeAllowed(ctx, o, sending) {
			return ErrRejected
		}
		c.SetDeadline(time.Now().Add(writeIdle))
		n := min(int64(len(buf)), left)
		if sending && e.cfg.BytesPerSecond > 0 {
			n = min(n, max(1, e.cfg.BytesPerSecond/4))
		}
		if _, err := io.ReadFull(in, buf[:n]); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wrote, err := out.Write(buf[:n])
		if err != nil {
			return err
		}
		if int64(wrote) != n {
			return io.ErrShortWrite
		}
		left -= n
	}
	return nil
}

// WriteDrive creates a file when previous is empty, otherwise replaces
// only contents matching previous (RemoteDrive.SHA256). The source stays
// open at its original offset. Never blindly retry ErrDriveUncertain.
func (e *Engine) WriteDrive(ctx context.Context, peer, share, name, previous string, f *os.File) (string, error) {
	return e.writeDrive(ctx, peer, share, name, previous, f, false, false)
}

func (e *Engine) writeDrive(ctx context.Context, peer, share, name, previous string, f *os.File, resume, discard bool) (string, error) {
	if f == nil || !validShare(share) || !writePath(name) || previous != "" && !validDigest(previous) {
		return "", ErrFile
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > e.cfg.MaxFileSize {
		return "", ErrFile
	}
	o := DriveWriteOffer{PeerID: peer, Pin: e.targetPin(ctx, peer), Share: share, Name: name, Size: info.Size(), Previous: previous, Discard: discard}
	if peer == "" || !validDigest(o.Pin) {
		return "", ErrUntrusted
	}
	if !e.writeAllowed(ctx, o, true) {
		return "", ErrRejected
	}
	ctx, cancel := context.WithCancel(WithTarget(ctx, peer, o.Pin))
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	// One separate lane from offer through commit. A waiting human
	// must not starve ordinary file chunks or non-replayable streams.
	e.mu.Lock()
	if e.writeSending {
		e.mu.Unlock()
		return "", ErrBusy
	}
	e.writeSending = true
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.writeSending = false; e.mu.Unlock() }()
	caps, err := e.PeerCapabilities(ctx, peer)
	if err != nil {
		return "", err
	}
	if !caps.DriveWrite || resume && !caps.DriveResume {
		return "", ErrDriveUnsupported
	}
	dialCtx, done := context.WithTimeout(ctx, ioTimeout)
	defer done()
	raw, err := e.cfg.Dial(dialCtx, peer)
	if err != nil {
		return "", err
	}
	defer raw.Close()
	interrupt := context.AfterFunc(ctx, func() { raw.Close() })
	defer interrupt()
	raw.SetDeadline(time.Now().Add(ioTimeout))
	c, err := e.secure(dialCtx, raw, peer, false)
	if err != nil {
		return "", err
	}
	if digest(c.ConnectionState().PeerCertificates[0].Raw) != o.Pin || !e.writeAllowed(ctx, o, true) {
		return "", ErrRejected
	}
	if e.cfg.OnRoute != nil {
		e.cfg.OnRoute(peer, raw, true)
	}
	enc := base64.RawURLEncoding.EncodeToString
	if previous == "" {
		previous = "new"
	}
	c.SetDeadline(time.Now().Add(writeIdle))
	var offset int64
	h := sha256.New()
	if resume {
		offset, err = e.prepareDriveResume(ctx, c, o, f, info, h, discard)
		if err != nil || discard {
			return "", err
		}
	} else {
		_, err = fmt.Fprintf(c, "PUT %s HTTP/1.1\r\nHost: tailshare\r\nExpect: 100-continue\r\nTailShare-Share: %s\r\nTailShare-Name: %s\r\nTailShare-Previous: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", driveWritePath, enc([]byte(share)), enc([]byte(name)), previous, o.Size+64)
	}
	if err != nil {
		return "", err
	}
	lim := &io.LimitedReader{R: c, N: 8192}
	br := bufio.NewReader(lim)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		return "", err
	}
	if res.StatusCode != 100 {
		return "", writeResponseError(res.StatusCode)
	}
	if b := e.cfg.Resources; b != nil {
		wait, endWait := context.WithTimeout(ctx, writeIdle/2)
		err = b.acquireUpload(wait, e.ctx, o.Size <= 1<<20)
		endWait()
		if err != nil {
			return "", err
		}
		defer b.releaseUpload()
	}
	source := paced{ctx: ctx, engine: e, input: io.NewSectionReader(f, offset, o.Size-offset)}
	buf := buffers.Get().(*[128 << 10]byte)
	err = e.copyDriveBytes(ctx, c, source, io.MultiWriter(c, h), o, true, o.Size-offset, buf[:])
	releaseBuffer(buf)
	if err != nil {
		return "", err
	}
	end, err := f.Stat()
	if err != nil || !sameDriveFile(info, end) {
		return "", ErrFile
	}
	if !e.writeAllowed(ctx, o, true) {
		return "", ErrRejected
	}
	sum := hex.EncodeToString(h.Sum(nil))
	c.SetWriteDeadline(time.Now().Add(writeIdle))
	// The receiver may need to hash two large files after the upload.
	c.SetReadDeadline(time.Now().Add(24 * time.Hour))
	if _, err = io.WriteString(c, sum); err != nil {
		return sum, ErrDriveUncertain
	}
	res, err = http.ReadResponse(br, nil)
	if err != nil {
		return sum, ErrDriveUncertain
	}
	if res.StatusCode != 201 {
		return "", writeResponseError(res.StatusCode)
	}
	if len(res.Header.Values("TailShare-SHA256")) != 1 || res.Header.Get("TailShare-SHA256") != sum {
		return sum, ErrDriveUncertain
	}
	return sum, nil
}
func writeResponseError(code int) error {
	switch code {
	case 409:
		return ErrBusy
	case 403:
		return ErrRejected
	case 412:
		return ErrDriveConflict
	case 413, 422:
		return ErrFile
	default:
		return ErrProtocol
	}
}
