package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"testing"
)

func TestSyncPrefixBounds(t *testing.T) {
	const block = 4 << 20
	data := bytes.Repeat([]byte{7}, block+31)
	for _, n := range []int64{-1, 1, block - 1, block, block + 1, int64(len(data)), int64(len(data)) + 1, 1 << 62} {
		p := syncPrefix{h: sha256.New()}
		frame := binary.BigEndian.AppendUint64(nil, uint64(n))
		sum := sha256.Sum256(data[:block])
		if n == int64(len(data)) {
			sum = sha256.Sum256(data)
		}
		frame = append(frame, sum[:]...)
		err := p.read(bytes.NewReader(frame), int64(len(data)))
		if n != block && n != int64(len(data)) {
			if err == nil {
				t.Fatal("invalid offset accepted", n)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.CopyBuffer(&p, io.LimitReader(bytes.NewReader(data), int64(len(data))), make([]byte, 57343)); err != nil || !p.matches() {
			t.Fatal(n, err)
		}
		p.sum[0] ^= 1
		if p.matches() {
			t.Fatal("corrupt digest accepted")
		}
	}
	p := syncPrefix{}
	if err := p.read(bytes.NewReader(make([]byte, 39)), 0); err == nil {
		t.Fatal("short header")
	}
}
