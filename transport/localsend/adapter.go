// Package localsend provides an opt-in LocalSend v2 HTTPS endpoint for an
// explicitly selected private IPv4 LAN. It does not import the TailShare
// engine, consult its trust store, or start any listeners on construction.
package localsend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	DefaultPort = 53317
	MaxFiles    = 32
	MaxText     = 16 << 10
	maxJSON     = 128 << 10
	prefix      = "/api/localsend/v2/"
)

var (
	ErrInvalid   = errors.New("localsend: invalid configuration or metadata")
	ErrDenied    = errors.New("localsend: permission denied")
	ErrProtocol  = errors.New("localsend: unexpected response")
	ErrIntegrity = errors.New("localsend: content mismatch")
	ErrPIN       = errors.New("localsend: receiver requires a PIN")
)

type Permission string

const (
	Register    Permission = "register"
	SendText    Permission = "send.text"
	SendFile    Permission = "send.file"
	ReceiveText Permission = "receive.text"
	ReceiveFile Permission = "receive.file"
)

// Peer metadata is untrusted. Fingerprint is SHA-256 of the DER leaf
// certificate in lowercase hex. A discovery hint is never a trust decision.
type Peer struct {
	Address     netip.AddrPort
	Fingerprint string
	Alias       string
}
type File struct {
	Name   string
	Media  string
	Size   int64
	SHA256 string // Optional on a remote offer. Always computed on receipt.
}
type Offer struct {
	Peer       Peer
	Permission Permission
	Files      []File
	Text       string
}

// Receipt.Paths contains absolute names in the private inbox, in Files order.
// Never auto-open files or treat their remote names as local paths.
type Receipt struct {
	Offer
	Paths []string
}
type Config struct {
	// Local is an interface address WITH its prefix length, e.g. 192.168.1.5/24.
	Local       netip.Prefix
	Port        uint16
	Alias       string
	Certificate tls.Certificate // Dedicated identity, never a TailShare network key.
	MaxBytes    int64           // Aggregate bytes per offer, including text.
	// Allow must check a pre-approved fingerprint and permission. It must be
	// concurrency-safe, fast, and support revocation while a transfer runs.
	Allow func(fingerprint string, permission Permission) bool
	// Confirm must obtain fresh user consent for the exact offer and honor
	// cancellation. It is called for both incoming and outgoing transfers.
	Confirm func(context.Context, Offer) bool
	// Required for receiving files. Provision a private, host-owned directory.
	Inbox string
	// Callbacks must be concurrency-safe and return promptly.
	Received func(Receipt)
	Found    func(Peer)
}
type Adapter struct {
	inboxInfo os.FileInfo
	cfg       Config
	info      device
}
type device struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	Fingerprint string `json:"fingerprint"`
	Port        uint16 `json:"port"`
	Protocol    string `json:"protocol"`
	Type        string `json:"deviceType"`
	Announce    bool   `json:"announce"`
	Download    bool   `json:"download"`
}

func sum(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
func token() string          { var b [24]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func validPin(pin string) bool {
	if len(pin) != 64 {
		return false
	}
	_, err := hex.DecodeString(pin)
	return err == nil
}
func label(s string, max int) bool {
	return len(s) > 0 && len(s) <= max && utf8.ValidString(s) && strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError }) < 0
}
func safeName(s string) bool {
	if !label(s, 240) || strings.ContainsAny(s, "/\\:*?\"<>|") || strings.HasSuffix(s, ".") {
		return false
	}
	base, _, _ := strings.Cut(strings.ToUpper(s), ".")
	base = strings.TrimSpace(base)
	switch base {
	case "NUL", "CON", "PRN", "AUX", "CONIN$", "CONOUT$":
		return false
	}
	if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
		if utf8.RuneCountInString(base[3:]) == 1 && strings.Contains("0123456789¹²³", base[3:]) {
			return false
		}
	}
	return true
}
func localIP(a netip.Addr) bool {
	return a.Is4() && (a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast())
}
func (a *Adapter) inLAN(ip netip.Addr) bool {
	return localIP(ip) && a.cfg.Local.Contains(ip) && a.cfg.Local.Addr().IsLoopback() == ip.IsLoopback()
}
func New(c Config) (*Adapter, error) {
	if !localIP(c.Local.Addr()) || c.Local.Bits() < 8 || c.MaxBytes <= 0 || c.MaxBytes > 8<<40 || c.Allow == nil || c.Confirm == nil || !label(c.Alias, 128) || len(c.Certificate.Certificate) != 1 || c.Certificate.PrivateKey == nil {
		return nil, ErrInvalid
	}
	if _, err := x509.ParseCertificate(c.Certificate.Certificate[0]); err != nil {
		return nil, ErrInvalid
	}
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	var inboxInfo os.FileInfo
	if c.Inbox != "" {
		st, err := os.Lstat(c.Inbox)
		if err != nil || !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 || !filepath.IsAbs(c.Inbox) || filepath.Clean(c.Inbox) != c.Inbox {
			return nil, ErrInvalid
		}
		// Windows resolves path-based FileInfo IDs lazily. Pin the ID now,
		// before a replacement could change what the first comparison sees.
		if !os.SameFile(st, st) {
			return nil, ErrInvalid
		}
		inboxInfo = st
	}
	return &Adapter{inboxInfo: inboxInfo, cfg: c, info: device{Alias: c.Alias, Version: "2.2", Port: c.Port, Protocol: "https", Type: "desktop", Fingerprint: strings.ToUpper(sum(c.Certificate.Certificate[0]))}}, nil
}
func (a *Adapter) permitted(pin string, p Permission) bool {
	return validPin(pin) && !strings.EqualFold(pin, a.info.Fingerprint) && a.cfg.Allow(strings.ToLower(pin), p)
}
func (a *Adapter) confirm(ctx context.Context, o Offer) bool {
	if ctx.Err() != nil || !a.permitted(o.Peer.Fingerprint, o.Permission) {
		return false
	}
	o.Files = append([]File(nil), o.Files...)
	return a.cfg.Confirm(ctx, o) && ctx.Err() == nil && a.permitted(o.Peer.Fingerprint, o.Permission)
}
func validDevice(d device) bool {
	return label(d.Alias, 128) && strings.HasPrefix(d.Version, "2.") && (d.Protocol == "" || d.Protocol == "https")
}

type metadata struct {
	ID      string  `json:"id"`
	Name    string  `json:"fileName"`
	Size    *int64  `json:"size"`
	Type    string  `json:"fileType"`
	Hash    string  `json:"sha256,omitempty"`
	Preview *string `json:"preview,omitempty"`
}
type proposal struct {
	Info  device              `json:"info"`
	Files map[string]metadata `json:"files"`
}
type acceptance struct {
	Session string            `json:"sessionId"`
	Files   map[string]string `json:"files"`
}

func validText(s string) bool {
	return len(s) > 0 && len(s) <= MaxText && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
func parse(data []byte, v any) bool {
	return len(data) <= maxJSON && utf8.Valid(data) && json.Unmarshal(data, v) == nil
}

// Bind writes and cleanup to the private directory approved at New.
func (a *Adapter) validInbox() bool {
	st, err := os.Lstat(a.cfg.Inbox)
	return err == nil && st.IsDir() && os.SameFile(a.inboxInfo, st) && (runtime.GOOS == "windows" || st.Mode().Perm()&0077 == 0)
}

func (a *Adapter) openInbox() (*os.Root, error) {
	if !a.validInbox() {
		return nil, ErrInvalid
	}
	root, err := os.OpenRoot(a.cfg.Inbox)
	if err != nil {
		return nil, err
	}
	st, err := root.Stat(".")
	if err != nil || !os.SameFile(a.inboxInfo, st) || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		root.Close()
		return nil, ErrInvalid
	}
	return root, nil
}
