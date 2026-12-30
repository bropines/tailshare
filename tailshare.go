// Package tailshare exchanges messages, files and directory trees over
// authenticated host-provided connections. Hosts supply identity, dialing,
// trust, consent and storage. See SDK.md for the integration contract.
package tailshare

import (
	"context"
	"crypto/tls"
	"github.com/bropines/tailshare/internal/core"
	"os"
)

const (
	Port        = core.Port
	StreamLimit = core.StreamLimit
)

type (
	DriveWriteGrant = core.DriveWriteGrant
	DriveWriteOffer = core.DriveWriteOffer
	AccessRequest   = core.AccessRequest
	Config          = core.Config
	Engine          = core.Engine
	Event           = core.Event
	Item            = core.Item
	Part            = core.Part
	WiFi            = core.WiFi
)

var (
	ErrDriveConflict    = core.ErrDriveConflict
	ErrDriveUncertain   = core.ErrDriveUncertain
	ErrDriveUnsupported = core.ErrDriveUnsupported
	ErrClosed           = core.ErrClosed
	ErrUntrusted        = core.ErrUntrusted
	ErrOffer            = core.ErrOffer
	ErrLink             = core.ErrLink
	ErrRejected         = core.ErrRejected
	ErrExpired          = core.ErrExpired
	ErrBusy             = core.ErrBusy
	ErrProtocol         = core.ErrProtocol
	ErrFile             = core.ErrFile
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

// Partial describes a paused Partial v2 download. Key is local to the inbox.
type Partial = core.Partial

// ListPartials lists inactive v2 downloads. Done is rechecked on resume.
func ListPartials(receiveDir string) ([]Partial, error) { return core.ListPartials(receiveDir) }

// DiscardPartial deletes one idle v2 download by opaque Key. Active jobs return ErrBusy.
func DiscardPartial(receiveDir, key string) error { return core.DiscardPartial(receiveDir, key) }

// WithDiscardOnCancel returns a send context and an explicit discard action.
// Calling the action requests removal on a connected Partial v2 receiver.
// Cancel the parent for a pause. Delivery of discard is best effort.
func WithDiscardOnCancel(parent context.Context) (context.Context, context.CancelFunc) {
	return core.WithDiscardOnCancel(parent)
}

// Drive publishes a read-only snapshot to selected pinned peers.
type Drive = core.Drive
type RemoteDrive = core.RemoteDrive
type DriveReader = core.DriveReader

// NewDrive indexes the caller's open file. Keep the handle open while serving.
func NewDrive(ctx context.Context, f *os.File, allowed map[string]string) (*Drive, error) {
	return core.NewDrive(ctx, f, allowed)
}

type DriveEntry = core.DriveEntry

type CacheConfig = core.CacheConfig
type SmartReader = core.SmartReader

func OpenPinnedDrive(ctx context.Context, id string, cfg CacheConfig) (*SmartReader, error) {
	return core.OpenPinnedDrive(ctx, id, cfg)
}
func ListPinned(dir string) ([]string, error) { return core.ListPinned(dir) }
func ClearDriveCache(dir string) error        { return core.ClearDriveCache(dir) }

// PinnedEntries lists verified snapshot IDs and sizes without touching cached blocks.
func PinnedEntries(ctx context.Context, dir string) ([]DriveEntry, error) {
	return core.PinnedEntries(ctx, dir)
}

// Optional SDK facilities. See docs/sdk-integration.md.
type (
	DoctorReport        = core.DoctorReport
	Capabilities        = core.Capabilities
	StorageInfo         = core.StorageInfo
	ContentStore        = core.ContentStore
	CASStats            = core.CASStats
	Outbox              = core.Outbox
	Job                 = core.Job
	MemoryPressure      = core.MemoryPressure
	ResourceBudget      = core.ResourceBudget
	ResourceLimits      = core.ResourceLimits
	ResourceStats       = core.ResourceStats
	ActivityStats       = core.ActivityStats
	PowerProfile        = core.PowerProfile
	ThermalLevel        = core.ThermalLevel
	TransferDiagnostics = core.TransferDiagnostics
)

const (
	MemoryNormal     = core.MemoryNormal
	MemoryLow        = core.MemoryLow
	MemoryCritical   = core.MemoryCritical
	PowerAuto        = core.PowerAuto
	PowerPerformance = core.PowerPerformance
	PowerBalanced    = core.PowerBalanced
	PowerEco         = core.PowerEco
	ThermalNormal    = core.ThermalNormal
	ThermalWarm      = core.ThermalWarm
	ThermalHot       = core.ThermalHot
	ThermalCritical  = core.ThermalCritical
)

func NewResourceBudget(limits ResourceLimits) (*ResourceBudget, error) {
	return core.NewResourceBudget(limits)
}

// ErrorCode categorizes errors without including host paths or peer names.
func ErrorCode(err error) string { return core.ErrorCode(err) }

type BatchEntry = core.BatchEntry
type Preview = core.Preview

// PresetBudget selects minimal, eco, balanced or performance.
func PresetBudget(name string) (*ResourceBudget, error) { return core.PresetBudget(name) }
