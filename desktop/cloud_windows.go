//go:build windows && (amd64 || arm64)

package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"github.com/bropines/tailshare"
	"golang.org/x/sys/windows"
)

// Minimal 64-bit Cloud Files ABI. Only FETCH_DATA and TRANSFER_DATA are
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

func init() { projectDrive = cloudProject }

//go:uintptrescapes
func cloudCall(proc *windows.LazyProc, args ...uintptr) error {
	hr, _, _ := proc.Call(args...)
	if int32(hr) < 0 {
		return fmt.Errorf("%s HRESULT 0x%08x", proc.Name, uint32(hr))
	}
	return nil
}
func cloudProject(parent context.Context, r *tailshare.RemoteDrive, dir string, ttl time.Duration, out io.Writer) (result error) {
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
	root, err := os.MkdirTemp(dir, "Drive-")
	if err != nil {
		return err
	}
	// Never unregister an existing folder. Keep the newly created root locked
	// against rename/deletion while it belongs to this provider.
	if err = localSelection([]string{root}); err != nil {
		return err
	}
	path := wide(root)
	handle, err := windows.CreateFile(path, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer func() { windows.CloseHandle(handle); _ = os.Remove(root) }() // only an empty directory
	original, err := os.Lstat(root)
	if err != nil || !original.IsDir() {
		return tailshare.ErrFile
	}
	ctx, cancel := context.WithTimeout(parent, ttl)
	defer cancel()
	var identity [32]byte
	if _, err = hex.Decode(identity[:], []byte(r.SHA256())); err != nil {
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
		now, err := os.Lstat(root)
		if err != nil || !os.SameFile(original, now) || localSelection([]string{filepath.Dir(root)}) != nil {
			result = errors.Join(result, errors.New("Drive directory changed, registration retained"))
			return
		}
		result = errors.Join(result, cloudCall(unreg, uintptr(unsafe.Pointer(path))))
		runtime.KeepAlive(&registration)
	}()
	h := hydration{source: r.CachedReader(), gate: make(chan struct{}, 2)}
	fetch := func(info *cloudInfo, params *cloudFetch) uintptr {
		if info == nil || params == nil || info.Size < 120 || params.Size < 32 {
			return 0
		}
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
		if info.IdentityLen == 32 && info.Identity != nil && *info.Identity == identity && info.Length == r.Size() {
			readCtx, stop := context.WithTimeout(ctx, 55*time.Second)
			defer stop()
			_ = h.read(readCtx, pos, left, func(off int64, b []byte) error {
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
	callbacks := [2]cloudCallback{{Fn: windows.NewCallback(fetch)}, {Kind: -1}}
	var key int64
	if err = cloudCall(connect, uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&callbacks)), 0, 0, uintptr(unsafe.Pointer(&key))); err != nil {
		return err
	}
	defer func() {
		cancel()
		result = errors.Join(result, cloudCall(disconnect, uintptr(key)))
		runtime.KeepAlive(&callbacks)
	}()
	entry := cloudEntry{Name: wide("TailShare.bin"), Attributes: windows.FILE_ATTRIBUTE_READONLY, Length: r.Size(), Identity: &identity[0], IdentityLen: 32, Flags: 2}
	if err = cloudCall(create, uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&entry)), 1, 0, 0); err != nil {
		return err
	}
	if entry.Result < 0 {
		return fmt.Errorf("placeholder HRESULT 0x%08x", uint32(entry.Result))
	}
	if err = json.NewEncoder(out).Encode(uiMsg{"path": filepath.Join(root, "TailShare.bin"), "bytes": r.Size(), "ttl": ttl.String()}); err != nil {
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
