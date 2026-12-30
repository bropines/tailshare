// Package tailshare exchanges messages, files and directory trees over
// authenticated host-provided connections. Hosts supply identity, dialing,
// trust, consent and storage. See SDK.md for the integration contract.
package tailshare

import (
	"context"
	"crypto/tls"
	"github.com/bropines/tailshare/internal/core"
)

const (
	Port        = core.Port
	StreamLimit = core.StreamLimit
)

type (
	Config = core.Config
	Engine = core.Engine
	Event  = core.Event
	Item   = core.Item
	Part   = core.Part
	WiFi   = core.WiFi
)

var (
	ErrClosed    = core.ErrClosed
	ErrUntrusted = core.ErrUntrusted
	ErrOffer     = core.ErrOffer
	ErrLink      = core.ErrLink
	ErrRejected  = core.ErrRejected
	ErrExpired   = core.ErrExpired
	ErrBusy      = core.ErrBusy
	ErrProtocol  = core.ErrProtocol
	ErrFile      = core.ErrFile
)

// New creates a single-use engine bound to the supplied host and profile.
func New(c Config) (*Engine, error) { return core.New(c) }

// LoadIdentity opens or creates a private certificate and key at path.
func LoadIdentity(path string) (tls.Certificate, error) { return core.LoadIdentity(path) }

// Fingerprint returns the lowercase SHA-256 digest of the leaf certificate.
func Fingerprint(c tls.Certificate) string { return core.Fingerprint(c) }

// WithTag identifies a local send in progress events without transmitting the tag.
func WithTag(ctx context.Context, tag string) context.Context { return core.WithTag(ctx, tag) }

// ValidateParts checks sizes, representations and link policy before queuing a bundle.
func ValidateParts(parts []Part) error { return core.ValidateParts(parts) }

// ParseWiFi decodes a bounded personal network configuration.
func ParseWiFi(data []byte) (WiFi, error) { return core.ParseWiFi(data) }

// ClearPartials removes idle file partials from an absolute private ReceiveDir.
// Returns payload bytes removed. Active writers in this process are skipped.
// Use only for explicit cleanup, never for network changes or app shutdown.
func ClearPartials(receiveDir string) (int64, error) { return core.ClearPartials(receiveDir) }
