package core

import (
	"encoding/binary"
	"os"
)

// Size alone cannot authenticate a prefix while workers write out of order.
// Keep an eight-byte conservative checkpoint. Missing/invalid bytes in a
// journal after process death cause a restart, never a successful delivery.
func recoverPrefix(part string) {
	name := part + ".writing"
	if st, err := os.Lstat(name); err == nil && st.Mode().IsRegular() {
		var prefix int64
		if st.Size() == 8 {
			if b, err := os.ReadFile(name); err == nil && len(b) == 8 {
				prefix = int64(binary.BigEndian.Uint64(b))
			}
		}
		if f, err := os.Lstat(part); err == nil && f.Mode().IsRegular() {
			if prefix < 0 || prefix > f.Size() {
				prefix = 0
			}
			if os.Truncate(part, prefix) != nil {
				return
			}
		}
		_ = os.Remove(name)
	}
}
func checkpoint(part string, n int64) error {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(n))
	return os.WriteFile(part+".writing", b[:], 0600)
}
