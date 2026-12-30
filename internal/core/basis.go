package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// AcceptWithBasis authorizes a Partial v2 file offer and equality probes
// against the SAME offsets of one user-selected previous version. The sender
// learns which offered blocks matched. Keep basis private, stable and open
// through the terminal event. The SDK never writes to the original.
func (e *Engine) AcceptWithBasis(id string, basis *os.File) error {
	if basis == nil {
		return ErrFile
	}
	st, err := basis.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ErrFile
	}
	return e.decide(id, true, nil, basis)
}

// Advertise possible matches, not verified bytes. Never persist these hints.
// Limit each new offset to one comparison per accepted offer.
func (s *reception) hintBasis() {
	if s.basis == nil || s.pieces == nil || s.batch {
		return
	}
	s.basisHints = make([]bool, len(s.targets[0].status))
	if s.available == nil {
		s.available = make([]byte, len(s.pieces.Bits))
	}
	for i := range s.basisHints {
		if !s.pieces.has(i) {
			s.basisHints[i] = true
			s.available[i/8] |= 1 << uint(i%8)
		}
	}
}

// First verify the basis range privately. Only copy a matching range and
// check the bytes again while copying, with the original final disk SHA.
func (e *Engine) copyBasis(ctx context.Context, basis *os.File, path string, off, n int64, sum string) bool {
	r := io.NewSectionReader(basis, off, n)
	h, err := e.fileHash(ctx, r)
	if err != nil || h != sum {
		return false
	}
	if pos, err := r.Seek(0, io.SeekCurrent); err != nil || pos != n {
		return false
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	h2 := sha256.New()
	limited := &io.LimitedReader{R: io.NewSectionReader(basis, off, n), N: n}
	err = e.hashReader(ctx, limited, io.MultiWriter(h2, io.NewOffsetWriter(f, off)))
	return f.Close() == nil && err == nil && limited.N == 0 && hex.EncodeToString(h2.Sum(nil)) == sum
}

func sameBasis(basis *os.File, part string) bool {
	st, err := basis.Stat()
	if err != nil {
		return true
	}
	for _, path := range []string{part, part + ".map", part + ".map.tmp", part + ".writing"} {
		other, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || os.SameFile(st, other) {
			return true
		}
	}
	return false
}
