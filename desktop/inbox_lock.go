package main

import (
	"os"
	"path/filepath"

	"github.com/bropines/tailshare"
)

// The SDK coordinates writers within one process. Serialize other desktop
// receivers and standalone cache commands using the same profile.
func lockInbox(profile string) (*os.File, error) {
	path := filepath.Join(profile, "inbox.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = tryLockInbox(f); err != nil {
		f.Close()
		return nil, tailshare.ErrBusy
	}
	return f, nil
}
