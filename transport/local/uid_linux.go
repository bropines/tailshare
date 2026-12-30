package local

import "golang.org/x/sys/unix"

func peerUID(fd int) (uint32, bool) {
	u, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, false
	}
	return u.Uid, true
}
