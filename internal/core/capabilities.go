package core

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Capabilities describes a pinned endpoint, not an authorization decision.
// Known=false means a legacy peer answered without feature headers.
type Capabilities struct {
	DriveWrite, DriveResume                                        bool
	SelectiveBatch, DeliveryQuery, DurableReceipts                 bool
	Known, Files, FastFiles, PartialV2, Compression, Streams, WiFi bool
	MaxStreams                                                     int
	MaxFileSize                                                    int64
}

// PeerCapabilities probes without offering data or disclosing local paths.
func (e *Engine) PeerCapabilities(ctx context.Context, peer string) (Capabilities, error) {
	var c Capabilities
	err := e.exchange(context.WithValue(e.bind(ctx, peer), capabilityKey{}, &c), peer, "GET", hello, nil, "ready")
	return c, err
}

type capabilityKey struct{}

func (e *Engine) capabilityHeaders() string {
	flags := []string{"v1", "delivery"}
	e.mu.Lock()
	writable := e.writeGrant != nil && e.writeGrant.ctx.Err() == nil
	resume := writable && e.writeGrant.ResumeDir != ""
	e.mu.Unlock()
	if resume {
		flags = append(flags, "drive-resume2")
	}
	if writable {
		flags = append(flags, "drive-write1")
	}
	if e.cfg.ReceiptDir != "" {
		flags = append(flags, "receipts")
	}
	size := int64(0)
	if e.cfg.ReceiveDir != "" {
		size = e.cfg.MaxFileSize
		flags = append(flags, "files", "fast", "partial2", "select")
		if e.cfg.Compression && !e.cfg.LowPower && e.cfg.Resources.compressionAllowed() {
			flags = append(flags, "codec")
		}
	}
	if e.cfg.ConsumeStream != nil {
		flags = append(flags, "stream")
	}
	if e.cfg.AllowWiFi {
		flags = append(flags, "wifi")
	}
	return "TailShare-Features: " + strings.Join(flags, ",") + "\r\nTailShare-Max-Streams: " + strconv.Itoa(min(e.cfg.MaxStreams, e.cfg.Resources.streamLimit())) + "\r\nTailShare-Max-File: " + strconv.FormatInt(size, 10) + "\r\n"
}

func parseCapabilities(h http.Header) (Capabilities, error) {
	var c Capabilities
	for _, s := range strings.Split(h.Get("TailShare-Features"), ",") {
		switch strings.TrimSpace(s) {
		case "v1":
			c.Known = true
		case "drive-resume2":
			c.DriveResume = true
		case "drive-write1":
			c.DriveWrite = true
		case "select":
			c.SelectiveBatch = true
		case "delivery":
			c.DeliveryQuery = true
		case "receipts":
			c.DurableReceipts = true
		case "files":
			c.Files = true
		case "fast":
			c.FastFiles = true
		case "partial2":
			c.PartialV2 = true
		case "codec":
			c.Compression = true
		case "stream":
			c.Streams = true
		case "wifi":
			c.WiFi = true
		}
	}
	if !c.Known {
		return Capabilities{}, nil
	}
	n, err := strconv.Atoi(h.Get("TailShare-Max-Streams"))
	size, err2 := strconv.ParseInt(h.Get("TailShare-Max-File"), 10, 64)
	if err != nil || err2 != nil || n < 1 || n > StreamLimit || size < 0 || size > 1<<40 || (size > 0) != c.Files || !c.Files && (c.FastFiles || c.PartialV2 || c.Compression) {
		return Capabilities{}, ErrProtocol
	}
	c.MaxStreams, c.MaxFileSize = n, size
	return c, nil
}

// StorageInfo is advisory. Admission still reserves space atomically at accept.
// FreeBytes is -1 if the filesystem cannot report available bytes.
type StorageInfo struct {
	Enabled                                              bool
	FreeBytes, MaxFileSize, MaxInboxBytes, ReservedBytes int64
}

func (e *Engine) Storage() StorageInfo {
	dir := e.cfg.ReceiveDir
	if dir == "" {
		return StorageInfo{FreeBytes: -1}
	}
	s := StorageInfo{true, freeSpace(dir), e.cfg.MaxFileSize, e.cfg.MaxInboxBytes, 0}
	inboxBudget.Lock()
	for _, n := range inboxBudget.byDir[dir] {
		s.ReservedBytes += n
	}
	inboxBudget.Unlock()
	return s
}

// ErrorCode returns a stable, log-safe category. Transport errors after a PUT
// do not prove non-delivery. Never use this alone to replay an operation.
func ErrorCode(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrDriveUncertain):
		return "uncertain"
	case errors.Is(err, ErrDriveConflict):
		return "conflict"
	case errors.Is(err, ErrDriveUnsupported):
		return "unsupported"
	case errors.Is(err, ErrClosed):
		return "closed"
	case errors.Is(err, ErrBusy):
		return "busy"
	case errors.Is(err, ErrUntrusted):
		return "untrusted"
	case errors.Is(err, ErrRejected):
		return "rejected"
	case errors.Is(err, ErrExpired):
		return "expired"
	case errors.Is(err, ErrProtocol):
		return "protocol"
	case errors.Is(err, ErrLink):
		return "link"
	case errors.Is(err, ErrOffer):
		return "offer"
	case errors.Is(err, syscall.ENOSPC):
		return "no_space"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	case errors.Is(err, ErrFile):
		return "file"
	case errors.As(err, &ne):
		if ne.Timeout() {
			return "timeout"
		}
		return "network"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return "disconnected"
	default:
		return "unknown"
	}
}
