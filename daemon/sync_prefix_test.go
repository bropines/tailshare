package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSyncPrefixBounds(t *testing.T) {
	const block = 4 << 20
	data := bytes.Repeat([]byte{7}, block+31)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), data, 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	want := syncFile{Bytes: int64(len(data)), SHA: fmt.Sprintf("%x", sha256.Sum256(data))}
	buf := make([]byte, 57343)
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
		for _, bad := range []bool{false, true} {
			p.h = sha256.New()
			offset := n
			if bad {
				p.sum[0] ^= 1
				offset = 0
			}
			var snapshot bytes.Buffer
			if _, err := treeRead(t.Context(), root, "file", want, buf, &snapshot, &p); err != nil {
				t.Fatal(n, err)
			}
			if p.offset != offset || !bytes.Equal(snapshot.Bytes(), data[offset:]) {
				t.Fatalf("prefix %d corrupt=%v: offset %d snapshot %d", n, bad, p.offset, snapshot.Len())
			}
			p.h.Write(snapshot.Bytes())
			if fmt.Sprintf("%x", p.h.Sum(nil)) != want.SHA {
				t.Fatal("wire digest differs from approved source")
			}
		}
		// Even a fully retained prefix must match the approved source.
		invalid := want
		invalid.SHA = fmt.Sprintf("%x", sha256.Sum256(nil))
		p = syncPrefix{offset: n, sum: sum, h: sha256.New()}
		if _, err := treeRead(t.Context(), root, "file", invalid, buf, new(bytes.Buffer), &p); err == nil {
			t.Fatal("unapproved source accepted")
		}
	}
	p := syncPrefix{}
	if err := p.read(bytes.NewReader(make([]byte, 39)), 0); err == nil {
		t.Fatal("short header")
	}
}
