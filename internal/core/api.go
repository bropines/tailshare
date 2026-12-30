// Package core implements the authenticated TailShare protocol.
package core

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"os"
	"time"
)

const Port = 28116

// StreamLimit is the largest supported per-direction chunk budget.
const StreamLimit = 32

// Config supplies host policies and callbacks. Callbacks must not call or
// wait for Engine.Close synchronously, including during file verification.
type Config struct {
	// NotifyDecision emits accepted and rejected for local consent decisions.
	NotifyDecision bool
	// AdaptiveBlocks opts into smaller Fast Send blocks for slow or power-limited uploads.
	AdaptiveBlocks bool
	// ReceiverFeedback requests and honors optional per-block window hints.
	// With Resources, also send hints to requesting peers on stored blocks.
	// No readings are sent. Both peers must opt in.
	ReceiverFeedback bool
	// Diagnostics attaches local cumulative timings to outgoing chunk progress.
	// Off by default. Timings are never sent to the peer.
	Diagnostics bool
	// Resources optionally shares a budget across engines. Nil preserves
	// the original limits and uses the process-wide sync.Pool.
	Resources *ResourceBudget
	// Authorize optionally restricts transfers in addition to pins and consent.
	// False denies access. Called repeatedly and concurrently without
	// holding engine locks. Return promptly, including for every file block.
	// Local offline copies remain host-managed.
	Authorize func(AccessRequest) bool
	// Drive optionally publishes one read-only snapshot to explicitly authorized peers.
	Drive       *Drive
	Certificate tls.Certificate
	// ReceiveDir must be a private absolute directory. Empty disables incoming files.
	ReceiveDir string
	// ReceiptDir opts into durable delivery receipts for chunked files and
	// batches. Use a dedicated private absolute directory outside ReceiveDir.
	// Keep it stable for this profile. Empty keeps only short-lived RAM receipts.
	ReceiptDir string
	// BatchHashWorkers opts into hashing events and 1–4 pre-offer workers.
	// Item.Open must support concurrent opens. Zero keeps serial preparation
	// without new events. LowPower always uses at most one worker.
	BatchHashWorkers int
	// ParallelSync overlaps the file flush with the mandatory full SHA-256
	// reread of a large single file. Batches can verify two files at a time
	// when MarkFile is nil. Ignored in eco mode.
	ParallelSync bool
	// DisableFastFiles forces the legacy pre-hash offer for outgoing single files.
	DisableFastFiles bool
	// LowPower limits concurrency and skips optional compression in both directions.
	LowPower bool
	// Compression opts into per-block encoding. Both endpoints must enable it.
	Compression bool
	// MaxFileSize limits an individual file. Default 1 TiB.
	MaxFileSize int64
	// MaxInboxBytes bounds accepted files including partials. Default 8 GiB.
	MaxInboxBytes int64
	// MarkFile can apply platform-specific download metadata before publication.
	MarkFile func(path string) error
	// BytesPerSecond limits aggregate upload throughput. Zero is unlimited.
	BytesPerSecond int64
	// MaxStreams bounds file chunks and one-pass streams separately in
	// each direction. Stream offers count toward the stream limit until
	// completion. Zero selects automatic (up to 32).
	MaxStreams int
	// Identify resolves an accepted connection's RemoteAddr through the host.
	Identify func(context.Context, net.Conn) (string, error)
	// Dial takes a stable peer ID. Resolve it and dial its current address on Port.
	Dial func(context.Context, string) (net.Conn, error)
	// ValidateReuse opts into outgoing connection reuse for one accepted v2 job.
	// Recheck local profile and peer policy before every subsequent PUT.
	// Return net.ErrClosed only for a retired transport. Other errors revoke reuse
	// and fail the transfer. A nil hook keeps fresh connections. Never read or write the connection.
	ValidateReuse func(context.Context, string, net.Conn) error
	// OnRoute optionally observes authenticated non-probe requests. The callback
	// must return promptly and must not read, write, close or retain the socket.
	OnRoute func(peerID string, conn net.Conn, outgoing bool)
	// OnBlockACK observes an authenticated stored block on the sender. Bytes
	// are encoded payload bytes and elapsed excludes local reads and pacing.
	// Called concurrently. Never retain or perform I/O on the connection.
	// A connection implementing RetireAfterACK() bool may opt out of pooling.
	OnBlockACK func(peer string, raw net.Conn, bytes int64, elapsed time.Duration)
	// Pin returns the trusted SHA256 leaf certificate digest in lowercase hex, or empty.
	Pin func(peerID string) string
	// Event must return promptly and must not call back into Engine synchronously.
	Event func(Event)
	// OnDelivered is called after writing a delivery response to the socket.
	// This can repeat after retries. It does not prove that the peer read it.
	// A one-shot host may use it to delay shutdown. Must return promptly.
	OnDelivered func(peerID string)
	// AllowWiFi enables explicit Wi-Fi offers. Credentials are only supplied
	// with the received event after consent.
	AllowWiFi bool
	// ConsumeStream opts into one-pass transfers after explicit Accept.
	// Drain exactly Total bytes synchronously and honor ctx. Do not retain
	// the reader. Only "received" confirms the final SHA-256.
	ConsumeStream func(context.Context, Event, io.Reader) error
	OfferTTL      time.Duration
}

type Event struct {
	BlockBytes int64 `json:",omitempty"`
	// Diagnostics is a new immutable snapshot per progress event when requested.
	Diagnostics *TransferDiagnostics `json:",omitempty"`
	// Verified chunk diagnostics for both directions. PayloadBytes excludes retries, TLS and headers.
	PayloadBytes, ReusedBytes int64
	Window, Retries           int
	WiFi                      *WiFi `json:"-"`
	Count                     int
	Tag                       string
	// Speed counts new logical bytes only, excluding resumed and reused ranges.
	BytesPerSecond, ETASeconds int64
	Size                       int    // link/text bytes (preserved for v1)
	Kind                       string // link, text, file, image, batch, stream, wifi
	Name                       string // display name
	MIME                       string
	Path                       string // private path, received file only
	Text                       string // received text only
	Total                      int64  // bytes for any kind
	Done                       int64  // bytes transferred
	Outgoing                   bool   // progress events
	Type                       string // offer, hashing, progress, received, expired, cancelled
	ID                         string
	PeerID                     string
	URL                        string // only received
}

// Item is a file or directory in a batch. Name is a slash-separated relative
// path. Open, when present, must return a fresh handle owned by the SDK.
type Item struct {
	Path, Name, MIME string
	Dir              bool
	Open             func() (*os.File, error)
}
type tagKey struct{}

// WithTag associates a local identifier with outgoing progress. It never goes on the wire.
func WithTag(ctx context.Context, tag string) context.Context {
	return context.WithValue(ctx, tagKey{}, tag)
}
