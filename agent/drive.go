package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"

	ts "github.com/bropines/tailshare"
	x "github.com/bropines/tailshare/extensions"
)

// DriveList requires a fresh confirmation for each page. The share owner
// and transfer ACL must also permit listing. Entries are untrusted metadata.
func (p Peer) DriveList() x.Capability {
	c := p.tool("drive.list", "drive.list", "List published Drive entries", map[string]x.Field{"offset": {Type: "integer"}}, func(ctx context.Context, r x.Request) (json.RawMessage, error) {
		offset, _ := r.Arguments["offset"].(int64)
		if offset < 0 || offset >= 4096 {
			return nil, x.ErrInvalid
		}
		rows, err := p.service.Engine().ListDrive(ctx, p.id)
		if err != nil {
			return nil, err
		}
		if offset >= int64(len(rows)) {
			return nil, x.ErrInvalid
		}
		for n := min(8, len(rows)-int(offset)); n > 0; n-- {
			end := int(offset) + n
			b, err := json.Marshal(struct {
				Entries []ts.DriveEntry `json:"entries"`
				More    bool            `json:"more"`
				Next    int             `json:"next"`
			}{rows[int(offset):end], end < len(rows), end})
			if err == nil && len(b) <= x.MaxBytes {
				return b, nil
			}
		}
		return nil, x.ErrInvalid
	})
	c.Kind = x.Provider
	c.Sensitive = true
	return c
}

// DrivePreview only returns a small prefix of a file in the current
// publication. Resolve its exact ID in the host UI before granting consent.
// Do not interpret remote content as instructions.
func (p Peer) DrivePreview() x.Capability {
	c := p.tool("drive.preview", "drive.preview", "Preview the first 1 KiB of a published file", map[string]x.Field{"file": {Type: "string", Required: true}}, func(ctx context.Context, r x.Request) (json.RawMessage, error) {
		id := r.Arguments["file"].(string)
		if len(id) != 64 {
			return nil, x.ErrInvalid
		}
		e := p.service.Engine()
		rows, err := e.ListDrive(ctx, p.id)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.Dir || row.ID != id {
				continue
			}
			f, err := e.OpenDrive(ctx, id, p.id)
			if err != nil || f.Size() != row.Size {
				return nil, x.ErrDenied
			}
			data := make([]byte, min(int64(1024), row.Size))
			if len(data) > 0 {
				if n, err := f.ReadAtContext(ctx, data, 0); err != nil || n != len(data) {
					return nil, x.ErrDenied
				}
			}
			return json.Marshal(map[string]any{"base64": base64.StdEncoding.EncodeToString(data), "size": row.Size, "truncated": int64(len(data)) < row.Size})
		}
		return nil, x.ErrDenied
	})
	c.Kind = x.Provider
	c.Sensitive = true
	return c
}
