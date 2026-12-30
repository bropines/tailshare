package core

import (
	"io"
	"os"
)

// The zero codec carries no body. Check its digest before changing the file,
// even for duplicates (f == nil). Publication still rehashes bytes on disk.
func storeZeroBlock(f *os.File, off, n int64, sum string) (int64, error) {
	if n <= 0 || n > chunkSize || off < 0 || off > 1<<40-n {
		return 0, ErrFile
	}
	if n == chunkSize {
		if sum != fullZeroDigest() {
			return 0, ErrFile
		}
	} else if sum != zeroDigest(n) {
		return 0, ErrFile
	}
	if f == nil {
		return n, nil
	}
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	// An unjournalled or previously failed block can contain stale data.
	// Replace every byte below EOF, including a partial overlap. No other
	// worker owns this range, but a later range may extend EOF concurrently.
	end := off + n
	existing := min(st.Size(), end)
	if !sparseZero(f, off, existing) && existing > off {
		if _, err = copyBlock(io.NewOffsetWriter(f, off), zeroReader{}, existing-off); err != nil {
			return 0, err
		}
	}
	if st.Size() < end {
		// Never truncate. This preserves later blocks regardless of arrival order.
		if _, err = f.WriteAt([]byte{0}, end-1); err != nil {
			return 0, err
		}
	}
	return n, nil
}
