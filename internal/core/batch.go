package core

import (
	"context"
	"fmt"
	"mime"
	"os"
	"path"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const chunkSize int64 = 4 << 20
const maxManifest = 12 << 20

type entry struct {
	Name, MIME, SHA256 string
	Total              int64
	Dir                bool
}

func (en entry) metadata() message {
	k := "file"
	if strings.HasPrefix(en.MIME, "image/") {
		k = "image"
	}
	return message{Kind: k, Name: path.Base(en.Name), MIME: en.MIME, Total: en.Total, SHA256: en.SHA256}
}

// Keep the same subset on all systems, including Windows device names.
func safeName(s string) bool {
	if s == "" || len(s) > 240 || s == "." || strings.TrimSpace(s) != s || strings.HasSuffix(s, ".") || strings.ContainsAny(s, "/\\:*?\"<>|") || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	base, _, _ := strings.Cut(strings.ToUpper(s), ".")
	base = strings.TrimSpace(base)
	switch base {
	case "NUL", "CON", "PRN", "AUX", "CONIN$", "CONOUT$":
		return false
	}
	if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
		suf := base[3:]
		if utf8.RuneCountInString(suf) == 1 && strings.Contains("0123456789¹²³", suf) {
			return false
		}
	}
	return true
}

func validateBatch(list []entry, limit int64) (int64, error) {
	if len(list) == 0 || len(list) > 4096 {
		return 0, ErrFile
	}
	type node struct {
		name          string
		explicit, dir bool
	}
	tree := map[string]node{}
	var total int64
	for _, en := range list {
		if len(en.Name) > 1024 || strings.Count(en.Name, "/") >= 32 {
			return 0, ErrFile
		}
		if en.Dir {
			if en.Total != 0 || en.SHA256 != "" || en.MIME != "" {
				return 0, ErrFile
			}
		} else if !validFile(en.metadata(), limit) || en.Total > 1<<40-total {
			return 0, ErrFile
		}
		total += en.Total
		parts := strings.Split(en.Name, "/")
		for i, s := range parts {
			if !safeName(s) {
				return 0, ErrFile
			}
			name := strings.Join(parts[:i+1], "/")
			key := strings.ToUpper(name)
			prev, ok := tree[key]
			explicit := i == len(parts)-1
			dir := !explicit || en.Dir
			if ok && (prev.name != name || prev.dir != dir || prev.explicit && explicit) {
				return 0, ErrFile
			}
			tree[key] = node{name, explicit || prev.explicit, dir}
			if len(tree) > 4096 {
				return 0, ErrFile
			}
		}
	}
	return total, nil
}

type source struct {
	probe, sparse, codec bool
	inline, inlineHash   string
	batchHash            string // complete one-block digest for opt-in prepared batches
	buffer               []byte // one immutable block, only for deferred-digest files
	item                 Item
	info                 os.FileInfo
	file                 *os.File      // borrowed for SendOpenFile
	hashes               []blockDigest // immutable after the offer, single files only
}

func (s source) open() (*os.File, func(), error) {
	if s.file != nil {
		return s.file, func() {}, nil
	}
	var f *os.File
	var err error
	if s.item.Open != nil {
		f, err = s.item.Open()
	} else {
		st, e := os.Lstat(s.item.Path)
		if e != nil || !st.Mode().IsRegular() {
			return nil, nil, ErrFile
		}
		f, err = os.Open(s.item.Path)
		if err == nil {
			fi, e := f.Stat()
			if e != nil || !os.SameFile(st, fi) {
				f.Close()
				return nil, nil, ErrFile
			}
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if f == nil {
		return nil, nil, ErrFile
	}
	return f, func() { f.Close() }, nil
}

func (s source) unchanged(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && os.SameFile(st, s.info) && st.Size() == s.info.Size() && st.ModTime().Equal(s.info.ModTime())
}

// SendBatch publishes a tree or a selection after a single consent decision.
func (e *Engine) SendBatch(ctx context.Context, peer string, items []Item) error {
	return e.sendBatch(ctx, peer, items, nil)
}

func (e *Engine) sendBatch(ctx context.Context, peer string, items []Item, parts []Part) error {
	ctx = e.bind(ctx, peer)
	if len(items)+len(parts) == 0 || len(items) > 4096-len(parts) {
		return ErrFile
	}
	sources := make([]source, len(items))
	list := make([]entry, len(items))
	for i, x := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.ctx.Err() != nil {
			return ErrClosed
		}
		if len(x.Name) > 1024 {
			return ErrFile
		}
		sources[i] = source{item: x}
		if x.Dir {
			continue
		}
		f, closeFile, err := sources[i].open()
		if err != nil {
			return err
		}
		st, err := f.Stat()
		closeFile()
		if err != nil || !st.Mode().IsRegular() || st.Size() > e.cfg.MaxFileSize {
			return ErrFile
		}
		sources[i].info = st
	}
	sort.SliceStable(sources, func(i, j int) bool {
		a, b := sources[i].info, sources[j].info
		return a == nil && b != nil || a != nil && b != nil && a.Size() < b.Size()
	})
	for i, s := range sources {
		list[i] = entry{Name: s.item.Name, Dir: s.item.Dir}
		if s.item.Dir {
			continue
		}
		list[i].Total = s.info.Size()
		typ := s.item.MIME
		if typ == "" {
			typ = mime.TypeByExtension(path.Ext(s.item.Name))
		}
		typ = strings.ToLower(strings.TrimSpace(strings.SplitN(typ, ";", 2)[0]))
		if typ == "" {
			typ = "application/octet-stream"
		}
		list[i].MIME = typ
	}
	id, err := newID()
	if err != nil {
		return err
	}
	if err := e.hashBatch(ctx, peer, id, sources, list); err != nil {
		return err
	}
	if len(parts) > 0 {
		inline := make([]source, len(parts), len(parts)+len(items))
		entries := make([]entry, len(parts), len(parts)+len(items))
		for i, p := range parts {
			inline[i], entries[i] = p.attachment(i)
		}
		sources = append(inline, sources...)
		list = append(entries, list...)
	}
	total, err := validateBatch(list, e.cfg.MaxFileSize)
	if err != nil {
		return err
	}
	m := message{ID: id, Kind: "batch", Name: fmt.Sprintf("%d items", len(list)), Total: total, Entries: list, Chunks: true}
	names, selectable := ctx.Value(selectableKey{}).(*[]string)
	m.selectable = selectable
	ctx = e.withUpload(ctx, peer, m)
	if err = e.exchange(ctx, peer, "POST", batchOffers, &m, "accepted"); err != nil {
		return err
	}
	if !m.Chunks || m.Offset != 0 {
		return ErrProtocol
	}
	if selectable {
		if len(m.selection) > 0 {
			filtered := make([]source, 0, len(m.Entries))
			for i, src := range sources {
				if chosen(m.selection, i) {
					filtered = append(filtered, src)
				}
			}
			sources, list = filtered, m.Entries
		}
		for _, en := range list {
			*names = append(*names, en.Name)
		}
	}
	return e.sendChunks(ctx, peer, m, sources, list)
}
