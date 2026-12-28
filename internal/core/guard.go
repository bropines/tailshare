package core

import (
	"bytes"
	"context"
	"encoding/json"
)

// An offer and every subsequent request (including retries) must be sent to
// exactly the same pinned certificate even if the host updates its address book.
type expectedPin struct{}

func (e *Engine) bind(ctx context.Context, peer string) context.Context {
	return context.WithValue(ctx, expectedPin{}, e.cfg.Pin(peer))
}

type manifest []entry

func (l *manifest) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return ErrProtocol
	}
	for dec.More() {
		if len(*l) >= 4096 {
			return ErrProtocol
		}
		var en entry
		if err := dec.Decode(&en); err != nil || len(en.Name) > 1024 || len(en.MIME) > 128 || len(en.SHA256) > 64 {
			return ErrProtocol
		}
		*l = append(*l, en)
	}
	_, err := dec.Token()
	return err
}
