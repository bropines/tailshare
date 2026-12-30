package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	x "github.com/bropines/tailshare/extensions"
)

// The UI loop owns all mutable state, including authorization prompts. MCP
// workers only exchange messages. No caller-supplied path or UI command
// crosses this boundary.
type controlCall struct {
	ctx     context.Context
	req     x.Request
	consent bool
	reply   chan controlResult
}
type controlResult struct {
	data json.RawMessage
	err  error
}
type controlPrompt struct {
	call        controlCall
	token       string
	cmd         uiCommand
	description string
	approved    bool
}
type controls struct {
	options map[string]string
	pins    map[string]string
	names   map[string]string
	calls   chan controlCall
	pending *controlPrompt
	recent  []transferRow
}

func (b *controls) invoke(ctx context.Context, r x.Request, consent bool) (json.RawMessage, error) {
	c := controlCall{ctx, r, consent, make(chan controlResult, 1)}
	select {
	case b.calls <- c:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case v := <-c.reply:
		return v.data, v.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *controls) consent(ctx context.Context, r x.Request) bool {
	_, err := b.invoke(ctx, r, true)
	return err == nil
}

func (b *controls) register(reg *x.Registry, pin string) error {
	for k, v := range b.options {
		if v != "1" || (k != "send" && k != "receive" && k != "manage") {
			return x.ErrInvalid
		}
	}
	for _, t := range []struct{ group, id, description, fields string }{
		{"send", "peers", "List paired destinations for this session", ""},
		{"send", "text", "Ask to queue plain text for a paired peer", "peer text"},
		{"send", "link", "Ask to queue an HTTP or HTTPS link for a paired peer", "peer url"},
		{"send", "file", "Ask user to select and queue one local file for a paired peer", "peer"},
		{"receive", "offers", "List incoming offers awaiting consent", ""},
		{"receive", "accept", "Ask to accept an incoming offer", "id"},
		{"receive", "reject", "Ask to reject an incoming offer", "id"},
		{"manage", "list", "List queued, running, resumable and recent transfers", ""},
		{"manage", "pause", "Ask to pause an active outgoing file transfer", "id"},
		{"manage", "resume", "Ask to retry a paused or failed file transfer", "id"},
		{"manage", "cancel", "Ask to stop one running or queued transfer", "id"},
	} {
		if b.options[t.group] != "1" {
			continue
		}
		cap := x.Capability{ID: "transfer." + t.id, Version: 1, Permission: "transfer." + t.group, Kind: x.Action, Description: t.description, Fields: map[string]x.Field{}, Handler: func(ctx context.Context, r x.Request) (json.RawMessage, error) { return b.invoke(ctx, r, false) }}
		if t.fields == "" {
			cap.Kind = x.Provider
			cap.Fields["offset"] = x.Field{Type: "integer"}
		}
		for _, k := range strings.Fields(t.fields) {
			cap.Fields[k] = x.Field{Type: "string", Required: true}
		}
		if err := reg.Register(cap); err != nil {
			return err
		}
		if err := reg.Grant(pin, cap.ID, 1, cap.Permission); err != nil {
			return err
		}
	}
	return nil
}

// Snapshot the paired set at enable time. Pairing another device never
// extends a live grant. Pin and state are checked again at commit.
func newControls(s *guiSession, options map[string]string, peers []guiPeer) *controls {
	b := &controls{options: maps.Clone(options), pins: map[string]string{}, names: map[string]string{}, calls: make(chan controlCall)}
	if len(options) > 0 {
		s.pins.mu.RLock()
		b.pins = maps.Clone(s.pins.pins)
		s.pins.mu.RUnlock()
		for _, p := range peers {
			b.names[p.id] = cleanLabel(p.name)
		}
	}
	return b
}

type controlView struct {
	s        *guiSession
	q        *scheduler
	inbox    *guiInbox
	write    func(uiMsg)
	dispatch func(uiCommand) error
}
type transferRow struct {
	ID     string `json:"id"`
	Peer   string `json:"peer"`
	State  string `json:"state,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
	Done   int64  `json:"done,omitempty"`
	Total  int64  `json:"total,omitempty"`
	detail string
}

func jobRow(id, state string, j job) transferRow {
	row := transferRow{ID: id, Peer: j.id, State: state, Kind: j.cmd}
	if j.cmd == "file" || j.cmd == "folder" || j.cmd == "files" {
		row.Name = filepath.Base(j.value)
		if j.source != nil {
			row.Total = j.source.Size()
		}
		if len(j.parts) > 0 {
			row.Name = fmt.Sprintf("%d items", len(j.parts))
		}
	}
	return row
}
func (b *controls) rows(v controlView, kind string) []transferRow {
	var rows []transferRow
	add := func(r transferRow) {
		if pin := b.pins[r.Peer]; pin != "" && v.s.pins.get(r.Peer) == pin {
			r.Name = cleanLabel(r.Name)
			rows = append(rows, r)
		}
	}
	if kind == "peers" {
		for _, id := range slices.Sorted(maps.Keys(b.pins)) {
			add(transferRow{ID: id, Peer: id, Name: b.names[id]})
		}
		return rows
	}
	for _, e := range v.inbox.waiting {
		if (kind == "offers") != (e.Type == "offer") {
			continue
		}
		state := "receiving"
		if e.Type == "offer" {
			state = "offer"
		}
		add(transferRow{ID: e.ID, Peer: e.PeerID, Kind: e.Kind, Name: e.Name, State: state, Done: e.Done, Total: max(e.Total, int64(e.Size)), detail: fmt.Sprintf("items=%d", e.Count)})
	}
	if kind == "offers" {
		return rows
	}
	for i := range v.q.pending {
		j := &v.q.pending[i]
		if j.ticket == "" {
			j.ticket = v.q.nextTicket()
		}
		if j.pin == b.pins[j.id] {
			add(jobRow(j.ticket, "queued", *j))
		}
	}
	for _, a := range v.q.running {
		if a.ctx.Err() != nil || a.pin != b.pins[a.id] {
			continue
		}
		row := jobRow(a.tag, "sending", a.job)
		row.Done = a.progress.Done
		row.Total = max(row.Total, a.progress.Total)
		add(row)
	}
	for _, f := range v.q.failures {
		if f.retry == nil || f.retry.cmd != "file" || f.retry.pin != b.pins[f.peer] {
			continue
		}
		row := jobRow(f.tag, "resumable", *f.retry)
		// Full local paths may be shown only to the native user.
		row.detail = strconv.Quote(f.retry.value)
		add(row)
	}
	if kind == "list" {
		for _, row := range b.recent {
			if slices.ContainsFunc(rows, func(other transferRow) bool { return row.ID == other.ID }) {
				continue
			}
			add(row)
		}
	}
	return rows
}

func (b *controls) finished(row transferRow) {
	if b.options["manage"] != "1" || b.pins[row.Peer] == "" {
		return
	}
	b.recent = append([]transferRow{row}, b.recent[:min(len(b.recent), 15)]...)
}

func page(rows []transferRow, offset int64) controlResult {
	if offset < 0 || offset > int64(len(rows)) {
		return controlResult{err: x.ErrInvalid}
	}
	end := min(len(rows), int(offset)+12)
	for {
		result := uiMsg{"items": append([]transferRow{}, rows[offset:end]...)}
		if end < len(rows) {
			result["next"] = end
		}
		data, err := json.Marshal(result)
		if err == nil && len(data) <= x.MaxBytes {
			return controlResult{data: data}
		}
		end--
		if end <= int(offset) {
			return controlResult{err: x.ErrInvalid}
		}
	}
}
func (b *controls) resolve(v controlView, r x.Request) (uiCommand, string) {
	action := strings.TrimPrefix(r.ID, "transfer.")
	arg := func(k string) string { s, _ := r.Arguments[k].(string); return s }
	peer := arg("peer")
	if pin := b.pins[peer]; peer != "" && pin != "" && v.s.pins.get(peer) == pin {
		c := uiCommand{Cmd: action, ID: peer, FP: pin}
		switch action {
		case "text":
			c.Value = arg("text")
		case "link":
			c.Cmd = "send"
			c.Value = arg("url")
			u, err := url.Parse(c.Value)
			if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(c.Value, "\"<>\\") || strings.IndexFunc(c.Value, unicode.IsSpace) >= 0 {
				return uiCommand{}, ""
			}
		case "file":
			return c, ""
		default:
			return uiCommand{}, ""
		}
		if strings.TrimSpace(c.Value) != "" {
			return c, c.Value
		}
		return uiCommand{}, ""
	}
	kind := "list"
	if action == "accept" || action == "reject" {
		kind = "offers"
	}
	for _, row := range b.rows(v, kind) {
		if row.ID != arg("id") {
			continue
		}
		c := uiCommand{Cmd: action, ID: row.ID, FP: b.pins[row.Peer], Outgoing: row.State != "offer" && row.State != "receiving"}
		switch action {
		case "pause":
			a := v.q.get(row.ID)
			if row.State != "sending" || row.Kind != "file" || a == nil || a.priority() == 0 || a.remove != nil || len(a.inline) > 0 {
				return uiCommand{}, ""
			}
		case "resume":
			if row.State != "resumable" || row.Kind != "file" {
				return uiCommand{}, ""
			}
		case "cancel":
			if row.State != "sending" && row.State != "queued" && row.State != "receiving" {
				return uiCommand{}, ""
			}
			if row.State == "queued" {
				c.Cmd = "cancel-queued"
			}
		case "accept", "reject":
			if row.State != "offer" {
				return uiCommand{}, ""
			}
		default:
			return uiCommand{}, ""
		}
		c.mcpPeer = row.Peer
		return c, fmt.Sprintf("%s · %s · %s · %d B\n%s\n%s", row.ID, row.State, row.Kind, row.Total, strconv.Quote(row.Name), row.detail)
	}
	return uiCommand{}, ""
}

func (b *controls) decision(d uiCommand) {
	p := b.pending
	if p == nil || p.token != d.ID || p.approved {
		return
	}
	if !d.Accepted || p.call.ctx.Err() != nil || (p.cmd.Cmd == "file" && !filepath.IsAbs(d.Value)) {
		b.pending = nil
		p.call.reply <- controlResult{err: x.ErrDenied}
		return
	}
	if p.cmd.Cmd == "file" {
		p.cmd.Value = d.Value
	}
	p.approved = true
	p.call.reply <- controlResult{}
}

func (b *controls) handle(v controlView, c controlCall) {
	deny := func() { c.reply <- controlResult{err: x.ErrDenied} }
	if c.ctx.Err() != nil || v.s.ctx.Err() != nil {
		deny()
		return
	}
	action := strings.TrimPrefix(c.req.ID, "transfer.")
	if c.req.Kind == x.Provider {
		offset, _ := c.req.Arguments["offset"].(int64)
		c.reply <- page(b.rows(v, action), offset)
		return
	}
	cmd, desc := b.resolve(v, c.req)
	if cmd.ID == "" {
		deny()
		return
	}
	if c.consent {
		if b.pending != nil {
			deny()
			return
		}
		var nonce [16]byte
		rand.Read(nonce[:])
		token := hex.EncodeToString(nonce[:])
		b.pending = &controlPrompt{call: c, token: token, cmd: cmd, description: desc}
		peer := cmd.mcpPeer
		if peer == "" {
			peer = cmd.ID
		}
		label := peer
		if name := b.names[peer]; name != "" && name != peer {
			label = strconv.Quote(name) + " · " + peer
		}
		v.write(uiMsg{"type": "mcp-confirm", "action": action, "id": token, "peer": label, "fp": cmd.FP, "value": desc})
		return
	}
	// Registry.Call creates one timeout context per invocation, shared
	// only between its consent callback and the post-consent handler.
	p := b.pending
	if p == nil || !p.approved || p.call.ctx != c.ctx || p.call.req.ID != c.req.ID || p.call.req.Principal != c.req.Principal {
		deny()
		return
	}
	b.pending = nil
	if cmd.Cmd != p.cmd.Cmd || cmd.ID != p.cmd.ID || cmd.mcpPeer != p.cmd.mcpPeer || cmd.FP != p.cmd.FP || cmd.Outgoing != p.cmd.Outgoing || desc != p.description {
		deny()
		return
	}
	if cmd.Cmd == "file" {
		cmd.mcpContext = c.ctx
		cmd.Value = p.cmd.Value
		if hostValidate != nil && hostValidate([]string{cmd.Value}) != nil {
			deny()
			return
		}
	}
	if c.ctx.Err() != nil || v.s.ctx.Err() != nil {
		deny()
		return
	}
	if cmd.Cmd == "cancel-queued" {
		i := slices.IndexFunc(v.q.pending, func(j job) bool { return j.ticket == cmd.ID })
		if i < 0 {
			deny()
			return
		}
		j := v.q.pending[i]
		v.q.pending = slices.Delete(v.q.pending, i, i+1)
		b.finished(jobRow(cmd.ID, "cancelled", j))
		j.cleanup()
		if j.request != "" {
			v.write(correlated(j.request, uiMsg{"type": "error", "message": "Отменено до начала отправки"}))
		}
	} else if err := v.dispatch(cmd); err != nil {
		deny()
		return
	}
	result := uiMsg{"applied": true}
	switch cmd.Cmd {
	case "text", "send", "file", "resume":
		j := &v.q.pending[len(v.q.pending)-1]
		j.ticket = v.q.nextTicket()
		result = uiMsg{"queued": true, "id": j.ticket}
	}
	data, err := json.Marshal(result)
	c.reply <- controlResult{data, err}
}
