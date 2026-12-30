package core

import "strconv"

// Keep candidate maps bounded by the original 1 TiB / 4 MiB limit.
// Geometry is negotiated only for a single Fast Send with Partial v2.
func validBlockSize(n, total int64) bool {
	return n >= 256<<10 && n <= chunkSize && n&(n-1) == 0 && total > 0 && total <= n*(1<<18)
}
func (e *Engine) preferBlock(total int64) string {
	if !e.cfg.AdaptiveBlocks || total <= 0 {
		return ""
	}
	n := chunkSize
	if e.cfg.LowPower || e.cfg.Resources.streamLimit() <= 2 {
		n = 1 << 20
	}
	if rate := e.cfg.BytesPerSecond; rate > 0 {
		for n > 256<<10 && n > rate {
			n /= 2
		}
	}
	for n < chunkSize && !validBlockSize(n, total) {
		n *= 2
	}
	return strconv.FormatInt(n, 10)
}
func (s *reception) unit() int64 {
	if s.pieces != nil && s.pieces.BlockSize > 0 {
		return s.pieces.BlockSize
	}
	return chunkSize
}
func (m message) unit() int64 {
	if m.blockBytes > 0 {
		return m.blockBytes
	}
	return chunkSize
}
func negotiatedBlock(raw string, total int64) int64 {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || !validBlockSize(n, total) {
		return 0
	}
	return n
}

// coarseCandidates collapses a fast-file map for a peer that only speaks
// 4 MiB blocks. Each candidate must cover every sub-block including a short
// tail. The receiver still verifies the sender's digest before crediting it.
func coarseCandidates(p pieceMap) []byte {
	if !validBlockSize(p.BlockSize, p.Total) {
		return nil
	}
	n := int((p.Total + p.BlockSize - 1) / p.BlockSize)
	if len(p.Bits) != (n+7)/8 {
		return nil
	}
	group := int(chunkSize / p.BlockSize)
	var coarse pieceMap
	for first := 0; first < n; first += group {
		end := min(n, first+group)
		i := first
		for i < end && p.has(i) {
			i++
		}
		if i == end {
			if coarse.Bits == nil {
				coarse.Bits = make([]byte, ((n+group-1)/group+7)/8)
			}
			coarse.mark(first / group)
		}
	}
	return coarse.Bits
}
