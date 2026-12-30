package local

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func endpoint(token string) (string, string, error) {
	if len(token) < 1 || len(token) > 64 {
		return "", "", os.ErrInvalid
	}
	for _, r := range token {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return "", "", os.ErrInvalid
		}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", "", err
	}
	sid := user.User.Sid.String()
	if sid == "" {
		return "", "", os.ErrPermission
	}
	// Restrict callers to a local name. Hashing also keeps case-sensitive
	// profile IDs distinct on a case-insensitive pipe namespace.
	name := fmt.Sprintf(`\\.\pipe\TailShare-IPC-v1-%s-%x`, sid, sha256.Sum256([]byte(token)))
	return name, "D:P(A;;GA;;;" + sid + ")", nil
}

func listen(path string) (net.Listener, error) {
	name, sd, err := endpoint(path)
	if err != nil {
		return nil, err
	}
	// go-winio creates an exclusive first instance and uses
	// FILE_PIPE_REJECT_REMOTE_CLIENTS on every server handle.
	return winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: sd})
}

func dial(ctx context.Context, path string) (net.Conn, error) {
	name, _, err := endpoint(path)
	if err != nil {
		return nil, err
	}
	// DialPipeContext requests the anonymous impersonation level.
	return winio.DialPipeContext(ctx, name)
}

func peerAllowed(c net.Conn, server bool) bool {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	pidOf := windows.GetNamedPipeClientProcessId
	if server {
		pidOf = windows.GetNamedPipeServerProcessId
	}
	var pid uint32
	if pidOf(windows.Handle(f.Fd()), &pid) != nil {
		return false
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	self := windows.GetCurrentProcessToken()
	a, errA := self.GetTokenUser()
	b, errB := token.GetTokenUser()
	return errA == nil && errB == nil && a.User.Sid.Equals(b.User.Sid) && self.IsElevated() == token.IsElevated()
}
