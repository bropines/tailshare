//go:build windows && (amd64 || arm64)

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/bropines/tailshare"
	"golang.org/x/sys/windows"
)

// Minimal 64-bit Cloud Files ABI. FETCH_DATA, CANCEL_FETCH_DATA and TRANSFER_DATA are
// supported. The identity is local and never interpreted as a filesystem path.
type cloudRegistration struct {
	Size          uint32
	Name, Version *uint16
	Root          *byte
	RootLen       uint32
	File          *byte
	FileLen       uint32
	Provider      windows.GUID
}
type cloudPolicy struct{ Size, Hydration, Population, Sync, Links, Management uint32 }
type cloudEntry struct {
	Name               *uint16
	Times              [4]int64
	Attributes         uint32
	Length             int64
	Identity           *byte
	IdentityLen, Flags uint32
	Result             int32
	USN                int64
}
type cloudCallback struct {
	Kind int32
	Fn   uintptr
}
type cloudInfo struct {
	Size              uint32
	Key               int64
	User, Volume, DOS uintptr
	Serial            uint32
	RootID            int64
	Root              uintptr
	RootLen           uint32
	FileID, Length    int64
	Identity          *[32]byte
	IdentityLen       uint32
	Path              uintptr
	Transfer          int64
	Priority          byte
	Vector, Process   uintptr
	Request           int64
}
type cloudFetch struct {
	Size, Pad, Flags uint32
	Offset, Length   int64
}
type cloudOp struct {
	Size, Type     uint32
	Key, Transfer  int64
	Vector, Status uintptr
	Request        int64
}
type cloudData struct {
	Size, Pad, Flags, Status uint32
	Buffer                   *byte
	Offset, Length           int64
}

var cloudDLL = windows.NewLazySystemDLL("cldapi.dll")
var cloudExecute = cloudDLL.NewProc("CfExecute")

func init() { projectDrive = cloudProject; projectCatalog = cloudCatalog }

//go:uintptrescapes
func cloudCall(proc *windows.LazyProc, args ...uintptr) error {
	hr, _, _ := proc.Call(args...)
	if int32(hr) < 0 {
		return fmt.Errorf("%s HRESULT 0x%08x", proc.Name, uint32(hr))
	}
	return nil
}
func cloudProject(parent context.Context, r *tailshare.SmartReader, dir string, ttl time.Duration, out io.Writer) (result error) {
	p, err := planProjection([]tailshare.DriveEntry{{Name: "TailShare.bin", ID: r.SHA256(), Size: r.Size()}})
	if err != nil {
		return err
	}
	h := hydration{source: r, gate: make(chan struct{}, 2)}
	return cloudRun(parent, dir, ttl, out, p, true, func(ctx context.Context, id [32]byte, size, start, length int64, emit func(int64, []byte) error) error {
		if n, ok := p.sizes[id]; !ok || n != size {
			return tailshare.ErrFile
		}
		return h.read(ctx, start, length, emit)
	})
}

func cloudCatalog(ctx context.Context, e *tailshare.Engine, peer, dir string, prefs settings, rows []tailshare.DriveEntry, ttl time.Duration, out io.Writer) error {
	p, err := planProjection(rows)
	if err != nil {
		return err
	}
	if err = localSelection([]string{dir}); err != nil {
		return err
	}
	cfg := prefs.cache(dir)
	release, err := cacheLease(dir, cfg.DiskBytes > 0)
	if err != nil {
		return err
	}
	defer release()
	h := catalogHydration{plan: p, gate: make(chan struct{}, 1), open: func(ctx context.Context, id string) (projectionReader, error) {
		src, err := e.OpenDrive(ctx, id, peer)
		if err != nil {
			return nil, err
		}
		return src.SmartReader(ctx, cfg)
	}}
	return cloudRun(ctx, dir, ttl, out, p, false, h.read)
}

type cloudRead func(context.Context, [32]byte, int64, int64, int64, func(int64, []byte) error) error

// NewCallback retains closures forever. Register a single pair of thunks,
// passing a numeric cookie instead of an escaping Go pointer to Windows.
var cloudSessions sync.Map
var cloudCookie atomic.Uintptr
var cloudCallbacks = [...]cloudCallback{{Fn: windows.NewCallback(cloudFetchData)}, {Kind: 2, Fn: windows.NewCallback(cloudCancelData)}, {Kind: -1}}

type cloudSession struct {
	ctx     context.Context
	read    cloudRead
	mu      sync.Mutex
	pending map[*cloudRequest]context.CancelFunc
	wg      sync.WaitGroup
}
type cloudRequest struct{ transfer, key, start, length int64 }

func cloudLookup(info *cloudInfo, params *cloudFetch) *cloudSession {
	if info == nil || params == nil || info.Size < 120 || params.Size < 32 {
		return nil
	}
	v, _ := cloudSessions.Load(info.User)
	s, _ := v.(*cloudSession)
	return s
}
func cloudRequestKey(info *cloudInfo) int64 {
	if uintptr(info.Size) >= unsafe.Sizeof(cloudInfo{}) {
		return info.Request
	}
	return 0
}
func cloudCancelData(info *cloudInfo, params *cloudFetch) uintptr {
	s := cloudLookup(info, params)
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for r, stop := range s.pending {
		if r.transfer == info.Transfer && r.key == cloudRequestKey(info) && params.Offset >= 0 && params.Length > 0 && params.Offset-r.start < r.length && r.start-params.Offset < params.Length {
			stop()
		}
	}
	return 0
}
func cloudFetchData(info *cloudInfo, params *cloudFetch) uintptr {
	s := cloudLookup(info, params)
	if s == nil {
		return 0
	}
	r := &cloudRequest{info.Transfer, cloudRequestKey(info), params.Offset, params.Length}
	s.mu.Lock()
	if s.pending == nil {
		s.mu.Unlock()
		return 0
	}
	readCtx, stop := context.WithTimeout(s.ctx, 55*time.Second)
	s.pending[r] = stop
	s.wg.Add(1)
	s.mu.Unlock()
	defer func() {
		stop()
		s.mu.Lock()
		delete(s.pending, r)
		s.mu.Unlock()
		s.wg.Done()
	}()
	op := cloudOp{Size: uint32(unsafe.Sizeof(cloudOp{})), Key: info.Key, Transfer: info.Transfer}
	if uintptr(info.Size) >= unsafe.Sizeof(cloudInfo{}) {
		op.Request = info.Request
	}
	pos, left := params.Offset, params.Length
	respond := func(p *cloudData) error {
		p.Size = uint32(unsafe.Sizeof(*p))
		err := cloudCall(cloudExecute, uintptr(unsafe.Pointer(&op)), uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(p)
		return err
	}
	if info.IdentityLen == 32 && info.Identity != nil {
		_ = s.read(readCtx, *info.Identity, info.Length, pos, left, func(off int64, b []byte) error {
			n := int64(len(b))
			err := respond(&cloudData{Buffer: &b[0], Offset: off, Length: n})
			if err == nil {
				pos += n
				left -= n
			}
			return err
		})
	}
	if left > 0 {
		_ = respond(&cloudData{Status: uint32(windows.STATUS_CLOUD_FILE_UNSUCCESSFUL), Offset: pos, Length: left})
	}
	return 0
}

// Open the directory itself, without following a junction, and deny rename
// while CFAPI operates on its path.
func lockCloudDir(name string) (windows.Handle, error) {
	h, err := windows.CreateFile(wide(name), windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	if !cloudDirectory(h, false) {
		windows.CloseHandle(h)
		return 0, tailshare.ErrFile
	}
	return h, nil
}
func cloudDirectory(h windows.Handle, registered bool) bool {
	var tag struct{ Attributes, Tag uint32 }
	if windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))) != nil || tag.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return false
	}
	// The registered sync root may carry IO_REPARSE_TAG_CLOUD[_1..F].
	return tag.Attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 || registered && tag.Tag&^0xf000 == 0x9000001a
}

// A profile ancestor could have moved while the provider was active.
// Reopen the path itself and compare its volume and file index with the
// handle captured before registration. Never unregister a replacement.
func sameCloudDir(name string, original windows.Handle, registered bool) bool {
	h, err := windows.CreateFile(wide(name), windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var a, b windows.ByHandleFileInformation
	return cloudDirectory(h, registered) && windows.GetFileInformationByHandle(original, &a) == nil && windows.GetFileInformationByHandle(h, &b) == nil && a.VolumeSerialNumber == b.VolumeSerialNumber && a.FileIndexHigh == b.FileIndexHigh && a.FileIndexLow == b.FileIndexLow
}

func cloudRun(parent context.Context, dir string, ttl time.Duration, out io.Writer, p *projection, single bool, read cloudRead) (result error) {
	reg := cloudDLL.NewProc("CfRegisterSyncRoot")
	unreg := cloudDLL.NewProc("CfUnregisterSyncRoot")
	connect := cloudDLL.NewProc("CfConnectSyncRoot")
	disconnect := cloudDLL.NewProc("CfDisconnectSyncRoot")
	create := cloudDLL.NewProc("CfCreatePlaceholders")
	for _, fn := range []*windows.LazyProc{reg, unreg, connect, disconnect, create, cloudExecute} {
		if err := fn.Find(); err != nil {
			return err
		}
	}

	if err := localSelection([]string{dir}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, ttl)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.MkdirTemp(dir, "Drive-")
	if err != nil {
		return err
	}
	path := wide(root)
	locks := map[string]windows.Handle{}
	// Own only fresh regular directories. Clean up from the leaves upwards.
	// RemoveDirectory cannot unlink a file or recursively delete user content.
	defer func() {
		for i := len(p.dirs) - 1; i >= -1; i-- {
			name := root
			if i >= 0 {
				name = filepath.Join(root, p.dirs[i])
			}
			if h, ok := locks[name]; ok {
				safe := localSelection([]string{name}) == nil && sameCloudDir(name, h, false)
				windows.CloseHandle(h)
				if safe {
					_ = windows.RemoveDirectory(wide(name))
				}
			}
		}
	}()
	for i := -1; i < len(p.dirs); i++ {
		if err = ctx.Err(); i >= 0 && err != nil {
			return err
		}
		name := root
		if i >= 0 {
			name = filepath.Join(root, p.dirs[i])
			if err = localSelection([]string{filepath.Dir(name)}); err != nil {
				return err
			}
			if err = os.Mkdir(name, 0700); err != nil {
				return err
			}
		}
		h, err := lockCloudDir(name)
		if err != nil {
			return err
		}
		locks[name] = h
	}
	if err = localSelection([]string{root}); err != nil {
		return err
	}
	var identity [32]byte
	if _, err = rand.Read(identity[:]); err != nil {
		return err
	}
	provider, err := windows.GUIDFromString("{47D5538D-2AA7-47B9-A2C8-1AD46D65B906}")
	if err != nil {
		return err
	}
	registration := cloudRegistration{Name: wide("TailShare Drive"), Version: wide("1"), Provider: provider, Root: &identity[0], RootLen: 32}
	registration.Size = uint32(unsafe.Sizeof(registration))
	policy := cloudPolicy{Size: uint32(unsafe.Sizeof(cloudPolicy{})), Population: 3} // PARTIAL, ALWAYS_FULL
	if err = cloudCall(reg, uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&registration)), uintptr(unsafe.Pointer(&policy)), 4); err != nil {
		return err
	}
	defer func() {
		if localSelection([]string{dir}) != nil || !sameCloudDir(root, locks[root], true) {
			result = errors.Join(result, errors.New("Drive directory changed, registration retained"))
			return
		}
		result = errors.Join(result, cloudCall(unreg, uintptr(unsafe.Pointer(path))))
		runtime.KeepAlive(&registration)
	}()

	s := &cloudSession{ctx: ctx, read: read, pending: map[*cloudRequest]context.CancelFunc{}}
	cookie := cloudCookie.Add(1)
	cloudSessions.Store(cookie, s)
	defer cloudSessions.Delete(cookie)
	var key int64
	if err = cloudCall(connect, uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&cloudCallbacks)), cookie, 0, uintptr(unsafe.Pointer(&key))); err != nil {
		return err
	}
	defer func() {
		cancel()
		s.mu.Lock()
		s.pending = nil
		s.mu.Unlock()
		s.wg.Wait()
		result = errors.Join(result, cloudCall(disconnect, uintptr(key)))
	}()
	for _, file := range p.files {
		if err = ctx.Err(); err != nil {
			return err
		}
		name := filepath.Join(root, file.Name)
		base := filepath.Dir(name)
		if err = localSelection([]string{dir}); err != nil {
			return err
		}
		for d := base; ; d = filepath.Dir(d) {
			h, ok := locks[d]
			if !ok || !cloudDirectory(h, d == root) || d == base && !sameCloudDir(d, h, d == root) {
				return tailshare.ErrFile
			}
			if d == root {
				break
			}
		}
		var id [32]byte
		if _, err = hex.Decode(id[:], []byte(file.ID)); err != nil {
			return err
		}
		entry := cloudEntry{Name: wide(filepath.Base(name)), Attributes: windows.FILE_ATTRIBUTE_READONLY, Length: file.Size, Identity: &id[0], IdentityLen: 32, Flags: 2}
		if err = cloudCall(create, uintptr(unsafe.Pointer(wide(base))), uintptr(unsafe.Pointer(&entry)), 1, 0, 0); err != nil {
			return err
		}
		if entry.Result < 0 {
			return fmt.Errorf("placeholder HRESULT 0x%08x", uint32(entry.Result))
		}
	}
	msg := uiMsg{"path": root, "entries": len(p.files) + len(p.dirs), "ttl": ttl.String()}
	if single {
		msg = uiMsg{"path": filepath.Join(root, "TailShare.bin"), "bytes": p.files[0].Size, "ttl": ttl.String()}
	}
	if err = json.NewEncoder(out).Encode(msg); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

// Guard pointer and alignment assumptions for both supported Windows ABIs.
var (
	_ [152]byte = [unsafe.Sizeof(cloudInfo{})]byte{}
	_ [112]byte = [unsafe.Offsetof(cloudInfo{}.Transfer)]byte{}
	_ [88]byte  = [unsafe.Offsetof(cloudInfo{}.Identity)]byte{}
	_ [144]byte = [unsafe.Offsetof(cloudInfo{}.Request)]byte{}
	_ [72]byte  = [unsafe.Sizeof(cloudRegistration{})]byte{}
	_ [24]byte  = [unsafe.Sizeof(cloudPolicy{})]byte{}
	_ [48]byte  = [unsafe.Sizeof(cloudOp{})]byte{}
	_ [88]byte  = [unsafe.Sizeof(cloudEntry{})]byte{}
	_ [40]byte  = [unsafe.Sizeof(cloudData{})]byte{}
	_ [16]byte  = [unsafe.Offsetof(cloudFetch{}.Offset)]byte{}
)
