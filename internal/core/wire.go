package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

type message struct {
	blockBytes    int64
	selectable    bool
	selection     []byte
	original      *AccessRequest
	Reuse         bool `json:"reuse,omitempty"`
	Streams       int  `json:"streams,omitempty"`
	auth          string
	sparse, codec bool
	candidates    []byte
	Chunks        bool     `json:"chunks,omitempty"`
	Entries       manifest `json:"entries,omitempty"`
	payload       io.Reader
	// Local chunk attempt only. A forced dial can still return to the pool.
	fresh, reused bool
	timing        *blockTiming // optional local PUT instrumentation, never serialized

	Protocol  int    `json:"protocol,omitempty"`
	ID        string `json:"id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Size      int    `json:"size,omitempty"`
	URL       string `json:"url,omitempty"`
	Text      string `json:"text,omitempty"`
	Name      string `json:"name,omitempty"`
	MIME      string `json:"mime,omitempty"`
	ResumeKey string `json:"resume_key,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Total     int64  `json:"total,omitempty"`
	Offset    int64  `json:"offset,omitempty"`
	State     string `json:"state,omitempty"`
}

var errLegacyOffer = errors.New("peer does not support deferred file digest")

func offerPath(path string) bool { return path == offers || path == batchOffers || path == fastOffers }

const (
	fastOffers    = "/v3/offers"
	batchOffers   = "/v2/offers"
	chunks        = "/v2/chunks/"
	finish        = "/v2/finish/"
	sessionStatus = "/v4/status/"
	discard       = "/v4/discard/"
	abort         = "/v2/abort/"
	hello         = "/v1/hello"
	offers        = "/v1/offers"
	transfers     = "/v1/transfers/"
	files         = "/v1/files/"
	maxBody       = 6*maxText + 256
)

func readJSON(r io.Reader, n int64, max int64, m *message) error {
	if n < 1 || n > max {
		return ErrProtocol
	}
	data := make([]byte, n)
	_, err := io.ReadFull(r, data)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, m)
}

// Serve consumes a listener supplied by the host. Only v2 chunk PUTs can share a connection.
func (e *Engine) Serve(l net.Listener) error {
	e.mu.Lock()
	if e.ctx.Err() != nil {
		e.mu.Unlock()
		l.Close()
		return ErrClosed
	}
	if e.listener != nil {
		e.mu.Unlock()
		l.Close()
		return ErrBusy
	}
	e.listener = l
	e.mu.Unlock()
	defer e.Close()
	// Leave room for offers, control requests and short messages under load.
	slots := make(chan struct{}, StreamLimit+24)
	for {
		c, err := l.Accept()
		if err != nil {
			if e.ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			go func() { defer func() { <-slots }(); e.handle(c) }()
		default:
			c.Close()
		}
	}
}
func (e *Engine) handle(c net.Conn) {
	defer c.Close()
	stop := context.AfterFunc(e.ctx, func() { c.Close() })
	defer stop()
	c.SetDeadline(time.Now().Add(ioTimeout))
	ctx, cancel := context.WithTimeout(e.ctx, ioTimeout)
	defer cancel()
	peer, err := e.cfg.Identify(ctx, c)
	if err != nil {
		return
	}
	conn, err := e.secure(ctx, c, peer, true)
	if err != nil {
		return
	}
	lim := &io.LimitedReader{R: conn, N: 8192}
	br := bufio.NewReader(lim)
	req, err := http.ReadRequest(br)
	if err != nil || req.Host != "tailshare" || len(req.TransferEncoding) > 0 || req.URL.RawQuery != "" {
		return
	}
	if digest(conn.ConnectionState().PeerCertificates[0].Raw) != e.cfg.Pin(peer) {
		return
	}
	if e.cfg.OnRoute != nil && req.RequestURI != hello {
		e.cfg.OnRoute(peer, c, false)
	}
	lim.N = maxBody
	state := "invalid"
	var offset int64
	var extra string
	var negotiated, reuse bool
	var streams int
	switch {
	case req.Method == "POST" && req.RequestURI == syncPath && req.ContentLength == 0:
		if br.Buffered() == 0 && req.Header.Get("Upgrade") == syncUpgrade {
			e.serveSync(conn, peer, digest(conn.ConnectionState().PeerCertificates[0].Raw))
		}
		return
	case req.Method == "POST" && (req.RequestURI == driveResumePath || req.RequestURI == driveDiscardPath) && req.ContentLength == 0 && br.Buffered() == 0,
		req.Method == "PUT" && req.RequestURI == driveWritePath:
		e.receiveDriveWrite(conn, peer, digest(conn.ConnectionState().PeerCertificates[0].Raw), req, lim)
		return
	case req.Method == "GET" && strings.HasPrefix(req.RequestURI, drivePath) && req.ContentLength == 0:
		e.serveDrive(conn, peer, digest(conn.ConnectionState().PeerCertificates[0].Raw), strings.TrimPrefix(req.RequestURI, drivePath))
		return
	case req.Method == "GET" && strings.HasPrefix(req.RequestURI, deliveryStatus) && req.ContentLength == 0:
		state = e.deliveryState(peer, digest(conn.ConnectionState().PeerCertificates[0].Raw), strings.TrimPrefix(req.RequestURI, deliveryStatus), nil)
	case req.Method == "GET" && strings.HasPrefix(req.RequestURI, sessionStatus) && req.ContentLength == 0:
		e.mu.Lock()
		state = "expired"
		if s := e.session(peer, strings.TrimPrefix(req.RequestURI, sessionStatus)); s != nil && s.sparse {
			state = "active"
		}
		e.mu.Unlock()
	case req.Method == "GET" && req.RequestURI == hello && req.ContentLength == 0:
		state = "ready"
		extra = e.capabilityHeaders()
	case req.Method == "POST" && offerPath(req.RequestURI):
		if req.RequestURI == fastOffers {
			state = "failed"
		}
		var m message
		bound := int64(2048)
		if req.RequestURI == batchOffers {
			select {
			case e.manifests <- struct{}{}:
			case <-ctx.Done():
				state = "busy"
				break
			}
			if state == "busy" {
				break
			}
			bound = maxManifest
			lim.N = bound
		}
		decodeErr := readJSON(req.Body, req.ContentLength, bound, &m)
		if req.RequestURI == batchOffers {
			<-e.manifests
		}
		if decodeErr != nil || (req.RequestURI == fastOffers) != (m.ResumeKey != "") || (m.Kind == "batch") != (req.RequestURI == batchOffers) {
			return
		}
		m.codec = e.cfg.Compression && !e.cfg.LowPower && e.cfg.Resources.compressionAllowed() && m.Chunks && req.Header.Get("TailShare-Codec") == "1"
		m.selectable = m.Kind == "batch" && req.Header.Get("TailShare-Select") == "1"
		m.sparse = m.Chunks && req.Header.Get("TailShare-Partial") == "2"
		if m.sparse && req.RequestURI == fastOffers {
			m.blockBytes = negotiatedBlock(req.Header.Get("TailShare-Block"), m.Total)
		}
		m.auth = digest(conn.ConnectionState().PeerCertificates[0].Raw)
		o, err := e.proposeMessage(peer, m)
		if err == ErrRejected {
			state = "rejected"
		} else if err == ErrBusy {
			state = "busy"
		} else if err == nil {
			conn.SetDeadline(time.Now().Add(e.cfg.OfferTTL + ioTimeout))
			disconnected := make(chan struct{})
			go func() { var b [1]byte; conn.Read(b[:]); close(disconnected) }()
			select {
			case allow, ok := <-o.decision:
				if !ok {
					state = "expired"
				} else if allow {
					state = "accepted"
					if o.session != nil {
						select {
						case <-o.session.ready:
							if o.session.initErr != nil {
								state = "busy"
							} else {
								negotiated = true
								if o.meta.codec {
									extra = "TailShare-Codec: 1\r\n"
								}
								if len(o.meta.selection) > 0 {
									extra += "TailShare-Selected: " + base64.StdEncoding.EncodeToString(o.meta.selection) + "\r\n"
								}
								reuse = m.Reuse
								streams = min(e.cfg.MaxStreams, e.cfg.Resources.streamLimit())
								offset = o.session.base
								if o.session.pieces != nil {
									if m.blockBytes != 0 {
										extra += fmt.Sprintf("TailShare-Block: %d\r\n", o.session.unit())
									}
									extra += "TailShare-Partial: 2\r\n"
									if len(o.session.available) > 0 {
										extra += "TailShare-Blocks: " + base64.StdEncoding.EncodeToString(o.session.available) + "\r\n"
									}
								}
							}
						case <-e.ctx.Done():
							return
						}
					} else if o.meta.Kind == "file" || o.meta.Kind == "image" {
						offset = e.resumeOffset(o)
					}
				} else {
					state = "rejected"
				}
			case <-disconnected:
				e.expire(m.ID, o, "cancelled")
				return
			case <-e.ctx.Done():
				return
			}
		}
	case req.Method == "PUT" && strings.HasPrefix(req.RequestURI, chunks):
		e.serveBlocks(c, conn, peer, lim, br, req)
		return
	case req.Method == "POST" && req.ContentLength == 0 && strings.HasPrefix(req.RequestURI, finish):
		state = e.endSession(peer, digest(conn.ConnectionState().PeerCertificates[0].Raw), strings.TrimPrefix(req.RequestURI, finish), false)
	case req.Method == "POST" && req.ContentLength == 0 && strings.HasPrefix(req.RequestURI, discard):
		state = e.discardUpload(peer, strings.TrimPrefix(req.RequestURI, discard))
	case req.Method == "POST" && req.ContentLength == 0 && strings.HasPrefix(req.RequestURI, abort):
		state = e.endSession(peer, digest(conn.ConnectionState().PeerCertificates[0].Raw), strings.TrimPrefix(req.RequestURI, abort), true)
	case req.Method == "PUT" && strings.HasPrefix(req.RequestURI, streamsPath):
		if req.ContentLength > sha256.Size && req.ContentLength <= e.cfg.MaxFileSize+sha256.Size && len(req.TransferEncoding) == 0 {
			lim.N = req.ContentLength
			if e.receiveStream(peer, strings.TrimPrefix(req.RequestURI, streamsPath), req.Body, req.ContentLength, c) == nil {
				state = "delivered"
			} else {
				state = "failed"
			}
		}
	case req.Method == "PUT" && strings.HasPrefix(req.RequestURI, files):
		if req.ContentLength >= 0 && req.ContentLength <= e.cfg.MaxFileSize {
			lim.N = req.ContentLength
			if e.receiveFile(peer, strings.TrimPrefix(req.RequestURI, files), req.Body, req.ContentLength, c) == nil {
				state = "delivered"
			}
		}
	case req.Method == "PUT" && strings.HasPrefix(req.RequestURI, transfers):
		var m message
		if readJSON(req.Body, req.ContentLength, maxBody, &m) != nil {
			return
		}
		if e.deliverMessage(peer, strings.TrimPrefix(req.RequestURI, transfers), m) == nil {
			state = "delivered"
		}
	}
	data, _ := json.Marshal(message{Protocol: 1, Streams: streams, Reuse: reuse, Chunks: negotiated, State: state, Offset: offset})
	_, writeErr := fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Type: application/json\r\n%sContent-Length: %d\r\n\r\n%s", extra, len(data), data)
	if writeErr == nil && state == "delivered" && e.cfg.OnDelivered != nil {
		e.cfg.OnDelivered(peer)
	}
}

func (e *Engine) exchange(parent context.Context, peer, method, path string, body *message, want string) error {
	return e.request(parent, peer, method, path, body, want, nil)
}
func (e *Engine) request(parent context.Context, peer, method, path string, body *message, want string, file *os.File) (result error) {
	// Closing a blocked socket on cancellation yields an OS-specific I/O
	// error. Preserve the caller's deadline/cancellation for CLI exit codes.
	defer func() {
		if result != nil && parent.Err() != nil {
			result = parent.Err()
		}
	}()
	if e.ctx.Err() != nil {
		return ErrClosed
	}
	var policy AccessRequest
	if e.cfg.Authorize != nil && !strings.HasPrefix(path, abort) && !strings.HasPrefix(path, discard) && !strings.HasPrefix(path, deliveryStatus) && path != hello {
		if offerPath(path) {
			pin, ok := parent.Value(expectedPin{}).(string)
			if !ok {
				pin = e.cfg.Pin(peer)
			}
			policy = body.access(peer, pin, true)
		} else {
			policy, _ = parent.Value(uploadPolicyKey{}).(AccessRequest)
		}
		if policy.PeerID != peer || policy.Kind == "" || !e.allowed(policy) {
			return ErrRejected
		}
	}
	ctx, cancel := context.WithTimeout(parent, ioTimeout)
	defer cancel()
	unhook := context.AfterFunc(e.ctx, cancel)
	defer unhook()
	var pool *chunkPool
	if body != nil && body.payload != nil {
		pool, _ = parent.Value(chunkPoolKey{}).(*chunkPool)
		if pool != nil && (peer != pool.peer || !strings.HasPrefix(path, chunks+pool.id+"/")) {
			return ErrProtocol
		}
	}
	var trace *probeTrace
	if path == hello {
		trace, _ = parent.Value(probeTraceKey{}).(*probeTrace)
	}
	var ch *channelConn
	if pool != nil && !body.fresh {
		ch = pool.take()
		body.reused = ch != nil
	}
	if ch == nil {
		var start time.Time
		if trace != nil {
			start = time.Now()
		}
		raw, err := e.cfg.Dial(ctx, peer)
		if trace != nil {
			trace.dial = time.Since(start)
		}
		if err != nil {
			return err
		}
		ch = &channelConn{raw: raw, born: time.Now()}
	}
	c := ch.raw
	interrupt := context.AfterFunc(parent, func() { c.Close() })
	shutdown := context.AfterFunc(e.ctx, func() { c.Close() })
	reusable := false
	defer func() {
		stopped := interrupt()
		if shutdown() && stopped && reusable && result == nil && parent.Err() == nil && e.ctx.Err() == nil {
			if e.cfg.OnBlockACK != nil {
				if path, ok := c.(interface{ RetireAfterACK() bool }); ok && path.RetireAfterACK() {
					c.Close()
					return
				}
			}
			pool.put(ch)
		} else {
			c.Close()
		}
	}()
	if err := c.SetDeadline(time.Now().Add(ioTimeout)); err != nil {
		return err
	}
	if ch.tls == nil {
		secured, err := e.secure(ctx, c, peer, false)
		if err != nil {
			return err
		}
		if trace != nil {
			trace.record(c, ch.born)
		}
		ch.tls = secured
	} else if e.cfg.ValidateReuse == nil {
		return ErrUntrusted
	} else if err := e.cfg.ValidateReuse(ctx, peer, c); err != nil {
		if err == net.ErrClosed {
			return err
		}
		return ErrUntrusted
	}
	conn := ch.tls
	if !e.stillTrusted(conn, peer) {
		return ErrUntrusted
	}
	if pin, ok := parent.Value(expectedPin{}).(string); ok && pin != digest(conn.ConnectionState().PeerCertificates[0].Raw) {
		return ErrUntrusted
	}
	if policy.Kind != "" && (policy.Pin != digest(conn.ConnectionState().PeerCertificates[0].Raw) || !e.allowed(policy)) {
		return ErrRejected
	}
	if e.cfg.OnRoute != nil && path != hello {
		e.cfg.OnRoute(peer, c, true)
	}
	var r io.Reader
	if file != nil {
		if _, err := file.Seek(body.Offset, io.SeekStart); err != nil {
			return err
		}
		conn.SetDeadline(time.Now().Add(streamTimeout))
		if body.Total > body.Offset {
			r = e.uploadReader(parent, conn, file, peer, *body)
		}
	} else if body != nil && body.payload != nil {
		r = &idleReader{r: body.payload, c: conn}
		conn.SetDeadline(time.Now().Add(streamTimeout))
	} else if body != nil {
		if offerPath(path) && body.Chunks {
			body.Reuse = e.cfg.ValidateReuse != nil
		}
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		if len(data) > maxManifest {
			return ErrFile
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, "https://tailshare"+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if file != nil {
		req.ContentLength = body.Total - body.Offset
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	if body != nil && body.payload != nil {
		req.ContentLength = body.Total
		if e.cfg.ReceiverFeedback && strings.HasPrefix(path, chunks) {
			req.Header.Set(feedbackHeader, "1")
		}
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	if offerPath(path) && body != nil && body.Chunks {
		if body.selectable {
			req.Header.Set("TailShare-Select", "1")
		}
		if path == fastOffers {
			if block := e.preferBlock(body.Total); block != "" {
				req.Header.Set("TailShare-Block", block)
			}
		}
		req.Header.Set("TailShare-Partial", "2")
		if e.cfg.Compression && !e.cfg.LowPower && e.cfg.Resources.compressionAllowed() && e.cfg.BytesPerSecond == 0 {
			req.Header.Set("TailShare-Codec", "1")
		}
	}
	if body != nil && body.payload != nil && body.Total == 0 && strings.HasPrefix(path, chunks) {
		req.Body = http.NoBody
	}
	req.Close = pool == nil
	var writeStart, ackStart time.Time
	var localStart time.Duration
	if body != nil && body.timing != nil {
		localStart = body.timing.local
		writeStart = time.Now()
	}
	if body != nil && body.payload != nil && strings.HasPrefix(path, chunks) && body.Total >= bulkBuffer && e.cfg.BytesPerSecond == 0 {
		if e.cfg.LowPower || e.cfg.Resources.streamLimit() <= 2 {
			err = writeBufferedRequest(conn, req, &ecoRequestBuffers)
		} else {
			err = writeBlockRequest(conn, req)
		}
	} else {
		err = req.Write(conn)
	}
	if !writeStart.IsZero() {
		body.timing.write += time.Since(writeStart)
		ackStart = time.Now()
	}
	if err != nil {
		return err
	}
	if file != nil {
		conn.SetReadDeadline(time.Now().Add(streamTimeout))
	}
	if offerPath(path) {
		conn.SetReadDeadline(time.Now().Add(time.Minute + ioTimeout))
	}
	bound := int64(8192)
	if offerPath(path) {
		bound = 64 << 10
	}
	br := bufio.NewReader(io.LimitReader(conn, bound))
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return err
	}
	if len(resp.TransferEncoding) > 0 || resp.ContentLength < 1 || resp.ContentLength > 512 {
		return ErrProtocol
	}
	defer resp.Body.Close()
	var reply message
	if decodeErr := readJSON(resp.Body, resp.ContentLength, 512, &reply); decodeErr != nil {
		if pool != nil && (decodeErr == io.ErrUnexpectedEOF || decodeErr == io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return ErrProtocol
	}
	if !writeStart.IsZero() {
		body.timing.ack += time.Since(ackStart)
	}
	if resp.StatusCode != 200 || reply.Protocol != 1 {
		return ErrProtocol
	}
	switch reply.State {
	case want:
		if e.cfg.ReceiverFeedback && want == "stored" && body != nil && body.timing != nil {
			body.timing.feedback = readFeedback(resp.Header)
		}
		if path == hello {
			if out, ok := parent.Value(capabilityKey{}).(*Capabilities); ok {
				*out, err = parseCapabilities(resp.Header)
				return err
			}
		}
		if pool != nil && !resp.Close && resp.ProtoMajor == 1 && resp.ProtoMinor == 1 {
			if br.Buffered() != 0 {
				return ErrProtocol
			}
			if !e.stillTrusted(conn, peer) {
				return ErrUntrusted
			}
			reusable = true
		}
		if e.cfg.OnBlockACK != nil && want == "stored" && !writeStart.IsZero() && body.Total > 0 && strings.HasPrefix(path, chunks) {
			elapsed := time.Since(writeStart) - (body.timing.local - localStart)
			if elapsed > 0 {
				e.cfg.OnBlockACK(peer, c, body.Total, elapsed)
			}
		}
		if offerPath(path) {
			if path == fastOffers && !reply.Chunks {
				return ErrProtocol
			}
			if reply.Offset < 0 || reply.Offset > body.Total {
				return ErrProtocol
			}
			if err := body.readSelection(resp.Header.Get("TailShare-Selected")); err != nil {
				return err
			}
			body.codec = reply.Chunks && req.Header.Get("TailShare-Codec") == "1" && resp.Header.Get("TailShare-Codec") == "1"
			if reply.Chunks && resp.Header.Get("TailShare-Partial") == "2" {
				if !body.Chunks || reply.Offset != 0 {
					return ErrProtocol
				}
				if raw := resp.Header.Get("TailShare-Block"); raw != "" {
					if req.Header.Get("TailShare-Block") == "" {
						return ErrProtocol
					}
					body.blockBytes = negotiatedBlock(raw, body.Total)
					if body.blockBytes == 0 {
						return ErrProtocol
					}
				}
				body.sparse = true
				if h := resp.Header.Get("TailShare-Blocks"); h != "" {
					list := body.Entries
					if body.Kind != "batch" {
						list = []entry{{Total: body.Total}}
					}
					bits, err := base64.StdEncoding.DecodeString(h)
					if err != nil || len(bits) != (piecesFor(list, body.unit())+7)/8 {
						return ErrProtocol
					}
					body.candidates = bits
				}
			}
			body.Offset = reply.Offset
			body.Reuse = body.Reuse && reply.Reuse && reply.Chunks
			body.Chunks = reply.Chunks
			if reply.Streams < 0 || reply.Streams > StreamLimit {
				return ErrProtocol
			}
			body.Streams = reply.Streams
		}
		return nil
	case "verifying":
		if !strings.HasPrefix(path, finish) {
			return ErrProtocol
		}
		return errVerifying
	case "invalid":
		// v0.3.6 and earlier explicitly return invalid for an unknown path.
		// Never replay an offer on timeout, disconnect or an ambiguous reply.
		if path == fastOffers {
			return errLegacyOffer
		}
		return ErrProtocol
	case "missing":
		if strings.HasPrefix(path, chunks) && body != nil && body.Total == 0 {
			return errMissingPiece
		}
		return ErrProtocol
	case "failed":
		return ErrFile
	case "busy":
		return ErrBusy
	case "expired":
		return ErrExpired
	case "rejected":
		return ErrRejected
	default:
		return ErrProtocol
	}
}
func (e *Engine) Probe(ctx context.Context, peer string) error {
	return e.exchange(ctx, peer, "GET", hello, nil, "ready")
}

func (e *Engine) SendLink(ctx context.Context, peer, s string) error {
	ctx = e.bind(ctx, peer)
	if !validLink(s) {
		return ErrLink
	}
	id, err := newID()
	if err != nil {
		return err
	}
	m := message{ID: id, Kind: "link", Size: len(s)}
	ctx = e.withUpload(ctx, peer, m)
	if err = e.exchange(ctx, peer, "POST", offers, &m, "accepted"); err != nil {
		return err
	}
	return e.exchange(ctx, peer, "PUT", transfers+id, &message{URL: s}, "delivered")
}

func validText(s string) bool {
	return len(s) > 0 && len(s) <= maxText && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// SendText delivers plain UTF-8. Clipboard access remains a user action in the host.
func (e *Engine) SendText(ctx context.Context, peer, s string) error {
	ctx = e.bind(ctx, peer)
	if !validText(s) {
		return ErrProtocol
	}
	id, err := newID()
	if err != nil {
		return err
	}
	m := message{ID: id, Kind: "text", Size: len(s)}
	ctx = e.withUpload(ctx, peer, m)
	if err = e.exchange(ctx, peer, "POST", offers, &m, "accepted"); err != nil {
		return err
	}
	return e.exchange(ctx, peer, "PUT", transfers+id, &message{Text: s}, "delivered")
}
