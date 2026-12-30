package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
)

// Private stdio protocol for platform frontends. Agent access requires an explicit native opt-in.
var requestID = regexp.MustCompile("^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$")

func correlated(request string, m uiMsg) uiMsg {
	if request != "" {
		m["request"] = request
	}
	return m
}

type shellPreview struct {
	ctx context.Context
	msg uiMsg
	ack chan bool
}

var hostRecipients func(*guiSession, []uiMsg)
var hostLocal func(*guiSession, uiCommand, tailshare.Event) error
var hostBrowse func(string) error
var hostImage func(string) (job, error)
var hostValidate func([]string) error

type uiCommand struct {
	mcpContext             context.Context
	mcpPeer                string // resolved locally, never decoded from JSON
	Lang                   string
	Options                map[string]string
	QUIC, Prehash          *bool
	RAM, Disk              *int64
	Prefetch               *bool
	Streams                *int
	Eco                    *bool
	Compression            *bool
	Accepted               bool
	Request                string
	Cmd, IP, ID, FP, Value string
	Paths                  []string
	Parts                  []tailshare.Part
	Quota, Rate            int64
	Outgoing               bool
}
type uiMsg map[string]any
type uiUpdate struct {
	e         tailshare.Event
	completed *outgoing
	err       error
	warning   bool
	refresh   bool
}

func runUI(ctx context.Context, api localAPI, in io.Reader, out io.Writer) error {
	return serveUI(ctx, api, in, out, net.Listen)
}

func serveUI(ctx context.Context, api localAPI, in io.Reader, out io.Writer, listen func(string, string) (net.Listener, error)) (result error) {
	return serveHostedUI(ctx, api, in, out, listen, nil)
}

func serveHostedUI(ctx context.Context, api localAPI, in io.Reader, out io.Writer, listen func(string, string) (net.Listener, error), previews <-chan shellPreview) (result error) {
	hosted := previews != nil
	var preview shellPreview
	var ticket uint64
	var expired <-chan struct{}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var scanErr, writeErr error
	input := make(chan uiCommand)
	go func() {
		defer close(input)
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 4096), 512<<10)
		for scanner.Scan() {
			var cmd uiCommand
			if json.Unmarshal(scanner.Bytes(), &cmd) != nil {
				cmd = uiCommand{Cmd: "invalid"}
			}
			select {
			case input <- cmd:
			case <-ctx.Done():
				return
			}
		}
		scanErr = scanner.Err()
	}()
	enc := json.NewEncoder(out)
	defer func() {
		if writeErr != nil {
			result = writeErr
		}
	}()
	var web *hostedWeb
	var webInput <-chan uiCommand
	write := func(m uiMsg) {
		localizeMessage(m)
		if web != nil && m["type"] != "drive" && m["type"] != "tool" && m["type"] != "mcp" && m["type"] != "mcp-confirm" && m["type"] != "mcp-expired" {
			web.Broadcast(m)
		}
		if writeErr != nil {
			return
		}
		if err := enc.Encode(m); err != nil {
			writeErr = err
			cancel()
		}
	}
	report := func(err error) {
		if err != nil {
			write(uiMsg{"type": "error", "message": err.Error()})
		}
	}
	status := func(s string) { write(uiMsg{"type": "status", "message": s}) }
	var listed map[string]string
	interfaces := func() {
		listed = trustedCandidates()
		if listed == nil {
			listed = map[string]string{}
		}
		write(uiMsg{"type": "interfaces", "ips": append([]string{}, lan.Addresses()...), "auto": autoAddresses(listed)})
	}
	webResults := make(chan uiMsg, 2)
	var tool activeTool
	var clips clipRing
	var resumeID, resumeFP, resumeDir string
	var panel drivePanel
	var s *guiSession
	var q scheduler
	var mailbox chan uiUpdate
	var history guiInbox
	var workers sync.WaitGroup
	exports := make(chan struct{}, 2)
	stopWeb := func() {
		if web != nil {
			if panel.web && panel.read != nil {
				panel.read()
				panel.web = false
			}
			web.Close()
			web = nil
			webInput = nil
			write(uiMsg{"type": "web", "running": false})
		}
	}
	var mcpPeers []guiPeer
	var mcp *mcpSession
	var mcpSessionID string
	var mcpDone <-chan struct{}
	stopMCP := func(code string) {
		if mcp != nil {
			mcp.stop()
			<-mcp.done
			if mcp.cleanupErr != nil {
				code = "cleanup"
			}
			mcp, mcpDone = nil, nil
		}
		msg := mcp.status(code)
		var nonce [16]byte
		rand.Read(nonce[:])
		mcpSessionID = hex.EncodeToString(nonce[:])
		msg["mcpSession"] = mcpSessionID
		write(msg)
	}
	closeSession := func() {
		if mcp != nil {
			stopMCP("")
		}
		if tool.stop != nil {
			tool.stop()
			tool = activeTool{}
		}
		stopWeb()
		q.cancelAll()
		if s != nil {
			s.close()
			write(uiMsg{"type": "disconnected"})
			s = nil
		}
		workers.Wait()
		if resumeID == "" {
			clips = clipRing{}
		}
		panel = drivePanel{}
		mailbox = nil
		q.running = nil
		history = guiInbox{}
	}
	defer func() {
		// The hosted UI owns both pipes. Once it exits, teardown events
		// have no reader. Keep reporting any earlier write failure.
		if hosted {
			write = func(uiMsg) {}
		}
		cancel()
		closeSession()
	}()
	peers := func() error {
		all, err := s.peers()
		if err != nil {
			return err
		}
		rows := []uiMsg{}
		mcpPeers = all
		for _, p := range all {
			row := uiMsg{"id": p.id, "name": cleanLabel(p.name), "online": p.online, "trusted": p.trusted, "fp": s.pins.get(p.id)}
			if s.auto != nil {
				row["route"] = "Tailscale"
				if s.auto.route(p.id) != "" {
					row["online"] = true
					row["route"] = "LAN"
					if p.online {
						row["route"] = "LAN + Tailscale"
					}
				}
			}
			rows = append(rows, row)
		}
		if hosted && hostRecipients != nil {
			hostRecipients(s, rows)
		}
		write(uiMsg{"type": "peers", "peers": rows})
		return nil
	}
	partials := func(force bool) error {
		items, err := tailshare.ListPartials(s.inbox)
		if err != nil {
			return err
		}
		rows := []uiMsg{}
		for _, p := range items {
			rows = append(rows, uiMsg{"id": p.Key, "name": p.Name, "done": p.Done, "total": p.Total})
		}
		if force || len(rows) > 0 {
			write(uiMsg{"type": "partials", "items": rows})
		}
		return nil
	}
	connect := func(ip string) error {
		if resumeID == "" {
			closeSession()
		}
		ch := make(chan uiUpdate, 128)
		sessionCtx, drop := context.WithCancel(ctx)
		post := func(u uiUpdate) bool {
			select {
			case ch <- u:
				return true
			default:
				if u.e.Type == "progress" {
					return true
				}
				drop()
				return false
			}
		}
		next, err := startListedSession(sessionCtx, api, ip, listed, listen, func(e tailshare.Event) bool { return post(uiUpdate{e: e}) }, func(e error) { post(uiUpdate{err: e}) })
		if err != nil {
			drop()
			return err
		}
		originalStop := next.stop
		next.stop = func() { drop(); originalStop() }
		s = next
		panel.events = make(chan driveResult, 4)
		mailbox = ch
		if next.local != nil {
			workers.Go(func() {
				if err := next.local.Respond(next.ctx, "TailShare", next.fp); err != nil && next.ctx.Err() == nil {
					post(uiUpdate{warning: true, err: err})
				}
			})
		}
		pairIP := s.ip
		if s.auto != nil {
			pairIP = ""
			workers.Go(func() {
				for {
					select {
					case <-next.ctx.Done():
						return
					case <-next.auto.changed:
						select {
						case ch <- uiUpdate{refresh: true}:
						case <-next.ctx.Done():
							return
						}
					}
				}
			})
		}
		png, err := pairingPNG(s.id, s.fp, pairIP)
		if err != nil {
			closeSession()
			return err
		}
		if resumeID == "" || s.id != resumeID || s.fp != resumeFP || s.dir != resumeDir {
			if resumeID != "" {
				q.cancelAll()
				history = guiInbox{}
				clips = clipRing{}
				write(uiMsg{"type": "disconnected"})
			}
			// An approval dialog can outlive a profile switch. Bind its
			// reply to this native UI generation, independent of the client key.
			var nonce [16]byte
			rand.Read(nonce[:])
			mcpPeers = nil
			mcpSessionID = hex.EncodeToString(nonce[:])
			write(uiMsg{"type": "ready", "mcpSession": mcpSessionID, "tools": nativeTools(s.local != nil), "quicAvailable": quicAvailable && s.local == nil, "quic": s.local == nil && s.prefs.QUIC && quicAvailable, "prehash": s.prefs.Prehash, "ram": s.prefs.RAM, "disk": s.prefs.Disk, "prefetch": s.prefs.Prefetch, "compression": s.prefs.Compression, "eco": s.prefs.Eco, "quota": s.prefs.Quota, "streams": s.prefs.Streams, "rate": s.prefs.Rate, "self": s.id, "fp": s.fp, "ip": s.ip, "qr": base64.StdEncoding.EncodeToString(png)})
		}
		if s.quicDegraded {
			report(errors.New("QUIC unavailable for incoming connections. TCP remains active. / Для входящих доступен только TCP."))
		}
		report(partials(resumeID != ""))
		return peers()
	}
	retries := func() {
		rows := []uiMsg{}
		for _, f := range q.failures {
			if f.retry != nil {
				rows = append(rows, uiMsg{"id": f.tag, "name": f.label, "peer": f.peer})
			}
		}
		write(uiMsg{"type": "resumable", "items": rows})
	}
	dispatch := func(c uiCommand) error {
		switch c.Cmd {
		case "mcp-status":
			write(mcp.status(""))
			return nil
		case "mcp-decision":
			if mcp != nil {
				mcp.controls.decision(c)
			}
			return nil
		case "mcp-disable":
			stopMCP("")
			return nil
		case "mcp-enable":
			switch {
			case !c.Accepted || c.Value == "" || c.Value != mcpSessionID:
				write(mcp.status("confirmation"))
			case s == nil || s.ctx.Err() != nil:
				write(mcp.status("disconnected"))
			case mcp != nil:
				write(mcp.status(""))
			default:
				next, err := startMCP(s, c.Options, mcpPeers)
				if err != nil {
					write(mcp.status("unavailable"))
					return nil
				}
				mcp, mcpDone = next, next.done
				write(mcp.status(""))
			}
			return nil
		}
		if c.Cmd == "tool-cancel" {
			if tool.stop != nil {
				tool.stop()
			}
			return nil
		}
		if tool.stop != nil && (tool.exclusive || c.Cmd == "connect" || c.Cmd == "settings" || c.Cmd == "pin" || c.Cmd == "unpin" || c.Cmd == "tool") {
			return tailshare.ErrBusy
		}
		if c.Cmd == "clipboard-image" {
			defer write(uiMsg{"type": "clipboard-imported", "value": c.Value})
		}
		switch c.Cmd {
		case "connect":
			return connect(c.IP)
		case "web-stop":
			if !hosted {
				return errUsage
			}
			stopWeb()
			return nil
		case "interfaces":
			interfaces()
			return nil
		}
		if s == nil || s.ctx.Err() != nil {
			return errors.New("Подключитесь к сети")
		}
		switch c.Cmd {
		case "web-probe", "web-status":
			return startWebDiagnostic(s, c, &workers, webResults)
		case "tool":
			spec, err := validateTool(s, c)
			if err != nil {
				return err
			}
			session := s
			if spec.Exclusive {
				if len(q.running)+len(q.pending)+len(history.waiting)+len(exports) > 0 || panel.read != nil || panel.share != nil || panel.mount != nil || preview.ack != nil || len(mailbox) > 0 {
					return tailshare.ErrBusy
				}
				stopWeb()
				if mcp != nil {
					stopMCP("")
				}
				resumeID, resumeFP, resumeDir = s.id, s.fp, s.dir
				s.close()
				s = nil
				workers.Wait()
				panel = drivePanel{}
				mailbox = nil
			}
			write(uiMsg{"type": "tool", "id": c.Value, "action": "started", "value": ""})
			parent := ctx
			if !spec.Exclusive {
				parent = session.ctx
			}
			tool = runTool(parent, session, c, spec, &clips, &workers)
			return nil
		case "web-open":
			if s.local != nil {
				return errors.New("Веб-интерфейс доступен только в режиме Tailscale")
			}
			if !hosted || hostBrowse == nil {
				return errUsage
			}
			if web == nil {
				// Each activation owns a fresh queue. Revocation also drops pending commands.
				commands := make(chan uiCommand, 16)
				h, err := startHostedWeb(ctx, func(c uiCommand) bool {
					select {
					case commands <- c:
						return true
					default:
						return false
					}
				})
				if err != nil {
					return err
				}
				web = h
				webInput = commands
				web.Broadcast(uiMsg{"type": "ready", "self": s.id})
				if err := peers(); err != nil {
					stopWeb()
					return err
				}
				for _, offer := range history.waiting {
					web.Broadcast(eventMessage(offer))
				}
			}
			if err := hostBrowse(web.URL()); err != nil {
				stopWeb()
				return errors.New("Не удалось открыть браузер")
			}
			write(uiMsg{"type": "web", "running": true})
			return nil
		case "drive-thumbnail", "drive-remove", "drive-mount", "drive-unmount", "drive-list", "drive-get", "drive-preview", "drive-share", "drive-stop", "drive-cancel", "drive-clear", "drive-pin", "drive-pins":
			if err := panel.start(s, c, &workers, false); err != nil {
				write(correlated(c.Request, uiMsg{"type": "drive", "action": "error", "value": err.Error(), "peer": c.ID}))
			}
			return nil
		case "settings":
			prefs := s.prefs
			if c.QUIC != nil && s.local == nil {
				if *c.QUIC && !quicAvailable {
					return errUsage
				}
				prefs.QUIC = *c.QUIC
			}
			if c.Prehash != nil {
				prefs.Prehash = *c.Prehash
			}
			if c.RAM != nil {
				prefs.RAM = *c.RAM
			}
			if c.Disk != nil {
				prefs.Disk = *c.Disk
			}
			if c.Prefetch != nil {
				prefs.Prefetch = *c.Prefetch
			}
			prefs.Quota, prefs.Rate = c.Quota, c.Rate
			if c.Compression != nil {
				prefs.Compression = *c.Compression
			}
			if c.Eco != nil {
				prefs.Eco = *c.Eco
			}
			if c.Streams != nil {
				prefs.Streams = *c.Streams
			}
			if err := prefs.save(s.dir); err != nil {
				return err
			}
			return connect(s.ip)
		case "peers":
			return peers()
		case "decode", "decode-image":
			raw := strings.TrimSpace(c.Value)
			if c.Cmd == "decode-image" {
				var err error
				raw, err = readPairingImage(c.Value)
				if err != nil {
					return err
				}
			}
			id, fp, ip, err := parsePairing(raw)
			if err != nil || (ip == "") != (s.local == nil) || fp == s.fp {
				return errPair
			}
			if err = s.validate(id); err != nil {
				return err
			}
			write(uiMsg{"type": "pair", "id": id, "fp": fp})
			return nil
		case "pin", "unpin":
			if c.ID == "" || c.ID == s.id {
				return errPair
			}
			if c.Cmd == "pin" {
				if !validPin(c.FP) || c.FP == s.fp {
					return errPair
				}
				if err := s.validate(c.ID); err != nil {
					return err
				}
				if err := s.pins.update(c.ID, c.FP); err != nil {
					return err
				}
				return peers()
			}
			if err := s.pins.update(c.ID, ""); err != nil {
				return err
			}
			return connect(s.ip)
		case "accept", "reject":
			for _, e := range history.waiting {
				if e.ID != c.ID {
					continue
				}
				if c.Cmd == "accept" {
					if err := s.engine.Accept(c.ID); err != nil {
						return err
					}
					e.Type = "progress"
				} else {
					if err := s.engine.Reject(c.ID); err != nil {
						return err
					}
					e.Type = "cancelled"
				}
				history.update(e)
				m := eventMessage(e)
				if s.auto != nil {
					m["route"] = s.auto.actual(e.PeerID, e.Outgoing)
				}
				write(m)
				return nil
			}
			return tailshare.ErrOffer
		case "partials":
			return partials(true)
		case "discard-partial":
			if !c.Accepted || c.ID == "" {
				return errUsage
			}
			if err := tailshare.DiscardPartial(s.inbox, c.ID); err != nil {
				return err
			}
			return partials(true)
		case "resume", "dismiss":
			if c.ID == "" {
				return errUsage
			}
			if c.Cmd == "resume" {
				if err := q.retryFailure(c.ID, s.pins); err != nil {
					return err
				}
			} else {
				q.dismissFailure(c.ID)
			}
			retries()
			return nil
		case "discard-all", "discard", "pause", "cancel":
			if c.Cmd == "discard-all" && (c.ID != "" || !c.Accepted) {
				return errUsage
			}
			if c.Cmd != "cancel" && c.Cmd != "discard-all" && c.ID == "" {
				return errUsage
			}
			if c.Cmd == "discard" && !c.Accepted {
				return errUsage
			}
			if c.Outgoing && c.ID != "" {
				if a := q.get(c.ID); a != nil {
					if c.Cmd == "discard" {
						a.discarded = true
						a.discard()
					} else {
						a.paused = c.Cmd == "pause"
						a.cancel()
					}
				}
				return nil
			}
			if c.ID != "" {
				if c.Cmd == "discard" {
					return s.engine.CancelAndDiscard(c.ID)
				}
				return s.engine.Cancel(c.ID)
			}
			for _, pending := range q.pending {
				if pending.request != "" {
					write(correlated(pending.request, uiMsg{"type": "error", "message": "Отменено до начала отправки"}))
				}
			}
			if c.Cmd == "discard-all" {
				for _, a := range q.running {
					a.discarded = true
					a.discard()
				}
			}
			q.cancelAll()
			retries()
			return nil
		case "open-link", "handler", "inbox":
			if !hosted || hostLocal == nil {
				return errUsage
			}
			if c.Cmd == "inbox" {
				return hostLocal(s, c, tailshare.Event{})
			}
			for _, e := range history.history {
				if e.ID == c.ID && e.Kind == "link" && e.URL != "" {
					return hostLocal(s, c, e)
				}
			}
			return tailshare.ErrOffer
		case "save":
			for _, e := range history.history {
				if e.ID == c.ID && e.Path != "" {
					select {
					case exports <- struct{}{}:
					default:
						return errors.New("Уже сохраняются два файла")
					}
					src := e.Path
					ch, session := mailbox, s
					workers.Go(func() {
						defer func() { <-exports }()
						var err error
						if e.Kind == "batch" {
							err = exportBatch(src, c.Value)
						} else {
							err = export(src, c.Value)
						}
						select {
						case ch <- uiUpdate{warning: true, err: err}:
						case <-session.ctx.Done():
						}
					})
					return nil
				}
			}
			return errors.New("Файл отсутствует в истории")
		case "bundle", "selection", "file", "files", "folder", "text", "send", "clipboard-image", "host-image":
			if c.FP == "" || s.pins.get(c.ID) != c.FP {
				return tailshare.ErrUntrusted
			}
			if len(q.pending) >= 32 {
				return errors.New("Очередь заполнена")
			}
			if hosted && hostValidate != nil && (c.Cmd == "selection" || c.Cmd == "bundle" && len(c.Paths) > 0) {
				if err := hostValidate(c.Paths); err != nil {
					return err
				}
			}
			j := job{cmd: c.Cmd, id: c.ID, value: c.Value}
			var err error
			switch c.Cmd {
			case "host-image":
				if !hosted || hostImage == nil || !c.Accepted {
					return errUsage
				}
				j, err = hostImage(c.ID)
			case "clipboard-image":
				j, err = importPNG(c.ID, c.Value)
			case "selection":
				j, err = gather(c.ID, c.Paths, true)
			case "bundle":
				j, err = gatherBundle(c.ID, c.Paths, c.Parts)
			case "files":
				j, err = gather(c.ID, c.Paths, false)
			case "folder":
				j, err = makeFolderJob(c.ID, c.Value)
			case "file":
				j.source, err = regularFile(c.Value)
			default:
				err = validateText(c.Value)
			}
			if err != nil {
				return err
			}
			// A removable disk can take longer to open than the MCP consent window.
			if c.mcpContext != nil && (c.mcpContext.Err() != nil || s.ctx.Err() != nil || s.pins.get(c.ID) != c.FP) {
				j.cleanup()
				return tailshare.ErrRejected
			}
			j.request = c.Request
			j.pin = c.FP
			q.pending = append(q.pending, j)
			return nil
		}
		return errors.New("Неизвестная команда")
	}
	interfaces()
	for {
		var calls <-chan controlCall
		var promptExpired <-chan struct{}
		if mcp != nil {
			calls = mcp.controls.calls
			if p := mcp.controls.pending; p != nil {
				promptExpired = p.call.ctx.Done()
			}
		}
		var disconnected <-chan struct{}
		if s != nil {
			disconnected = s.ctx.Done()
		}
		if s != nil {
			for a := q.next(s.ctx); a != nil; a = q.next(s.ctx) {
				session, ch := s, mailbox
				kind, name := a.cmd, ""
				switch a.cmd {
				case "file":
					name = filepath.Base(a.value)
				case "folder", "files":
					kind = "batch"
				case "send":
					kind = "link"
				}
				write(correlated(a.request, uiMsg{"type": "started", "outgoing": true, "id": a.tag, "peer": a.id, "name": name, "kind": kind}))
				status("Отправка…")
				workers.Go(func() {
					err := a.send(session.engine, session.pins)
					select {
					case ch <- uiUpdate{completed: a, err: err}:
					case <-session.ctx.Done():
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case call := <-calls:
			mcp.controls.handle(controlView{s, &q, &history, write, dispatch}, call)
		case <-promptExpired:
			b := mcp.controls
			write(uiMsg{"type": "mcp-expired", "id": b.pending.token})
			b.pending = nil
		case <-mcpDone:
			if s == nil || s.ctx.Err() != nil {
				stopMCP("")
			} else {
				stopMCP("closed")
			}
		case <-disconnected:
			closeSession()
			report(errors.New("Соединение закрыто"))
		case <-expired:
			preview = shellPreview{}
			expired = nil
		case p, ok := <-previews:
			if !ok {
				previews = nil
				continue
			}
			if p.ctx.Err() != nil {
				continue
			}
			if preview.ack != nil && preview.ctx.Err() == nil {
				select {
				case p.ack <- false:
				case <-p.ctx.Done():
				case <-ctx.Done():
					return ctx.Err()
				}
				continue
			}
			ticket++
			preview = p
			expired = p.ctx.Done()
			p.msg["id"] = strconv.FormatUint(ticket, 10)
			write(p.msg)
		case m := <-webResults:
			if hosted {
				if web != nil {
					web.Broadcast(m)
				}
			} else {
				write(m)
			}
		case m := <-tool.events:
			if m["action"] == "output" {
				write(m)
				continue
			}
			finished := tool
			tool = activeTool{}
			finished.stop()
			write(m)
			if finished.exclusive {
				if err := connect(finished.ip); err != nil {
					if s == nil {
						clips = clipRing{}
						write(uiMsg{"type": "disconnected"})
					}
					report(err)
				}
				resumeID, resumeFP, resumeDir = "", "", ""
				if s == nil {
					closeSession()
				}
			}
		case res := <-panel.events:
			if res.done {
				if res.mount {
					panel.mount = nil
				} else if res.share {
					panel.share = nil
				} else {
					panel.read = nil
				}
			}
			if res.web {
				if web != nil && panel.web {
					web.Broadcast(res.msg)
				}
			} else {
				write(res.msg)
			}
		case c := <-webInput:
			switch c.Cmd {
			case "web-probe", "web-status":
				if err := dispatch(c); err != nil && web != nil {
					web.Broadcast(correlated(c.Request, uiMsg{"type": "web-result", "action": "error"}))
				}
			case "drive-list", "drive-preview", "drive-thumbnail":
				if s != nil && web != nil {
					if err := panel.start(s, c, &workers, true); err != nil {
						web.Broadcast(correlated(c.Request, uiMsg{"type": "drive", "action": "error", "peer": c.ID, "value": err.Error()}))
					}
				}
			case "text", "send", "accept", "reject", "peers":
				report(dispatch(c))
			}
		case c, ok := <-input:
			if !ok {
				return scanErr
			}
			if c.Cmd == "previewed" && hosted {
				if preview.ack != nil && c.ID == strconv.FormatUint(ticket, 10) {
					select {
					case preview.ack <- c.Accepted:
					case <-expired:
					case <-ctx.Done():
						return ctx.Err()
					}
					preview = shellPreview{}
					expired = nil
				}
				continue
			}
			if c.Cmd == "quit" {
				return nil
			}
			if c.Request != "" && !requestID.MatchString(c.Request) {
				report(errUsage)
				continue
			}
			if err := dispatch(c); err != nil {
				if c.Cmd == "tool" {
					write(uiMsg{"type": "tool", "action": "error", "id": c.Value, "value": err.Error()})
					continue
				}
				write(correlated(c.Request, uiMsg{"type": "error", "message": err.Error()}))
			}
		case u := <-mailbox:
			if u.refresh {
				write(uiMsg{"type": "auto-state", "ip": s.auto.address()})
				report(peers())
				continue
			}
			if u.completed != nil {
				if mcp != nil {
					a := u.completed
					state := "delivered"
					if u.err != nil {
						state = "failed"
						if a.paused {
							state = "paused"
						} else if a.discarded || errors.Is(u.err, context.Canceled) {
							state = "cancelled"
						}
					}
					mcp.controls.finished(jobRow(a.tag, state, a.job))
				}
				q.finishJob(u.completed)
				if a := u.completed; u.err != nil && !a.discarded && a.priority() > 0 && a.remove == nil && len(a.inline) == 0 {
					q.recordFailure(a, u.err)
					retries()
				}
				message := ""
				if u.err != nil {
					message = u.err.Error()
				}
				write(correlated(u.completed.request, uiMsg{"type": "finished", "outgoing": true, "id": u.completed.tag, "message": message}))
				if u.err == nil {
					status("Доставлено")
				}
				if !u.completed.paused && !u.completed.discarded {
					report(u.err)
				}
				continue
			}
			if u.warning {
				if u.err == nil {
					status("Файл сохранён")
				}
				report(u.err)
				continue
			}
			if u.err != nil {
				closeSession()
				report(u.err)
				continue
			}
			e := u.e
			if e.Outgoing {
				a := q.get(e.Tag)
				if a == nil {
					continue
				}
				a.progress = e
			}
			if mcp != nil && !e.Outgoing && (e.Type == "received" || e.Type == "failed" || e.Type == "cancelled") {
				mcp.controls.finished(transferRow{ID: e.ID, Peer: e.PeerID, Kind: e.Kind, Name: e.Name, Total: e.Total, State: e.Type})
			}
			history.update(e)
			m := eventMessage(e)
			if s.auto != nil {
				m["route"] = s.auto.actual(e.PeerID, e.Outgoing)
			}
			write(m)
			if !e.Outgoing && (e.Kind == "file" || e.Kind == "image" || e.Kind == "batch") && (e.Type == "received" || e.Type == "cancelled" || e.Type == "failed") {
				report(partials(true))
			}
		}
	}
}

func eventMessage(e tailshare.Event) uiMsg {
	if e.Outgoing && e.Tag != "" {
		e.ID = e.Tag
	}
	value := e.Text
	if e.URL != "" {
		value = e.URL
	}
	return uiMsg{"type": e.Type, "id": e.ID, "peer": e.PeerID, "name": e.Name, "kind": e.Kind, "value": value, "total": e.Total, "done": e.Done, "outgoing": e.Outgoing, "payload": e.PayloadBytes, "reused": e.ReusedBytes, "window": e.Window, "retries": e.Retries, "speed": e.BytesPerSecond, "eta": e.ETASeconds, "count": e.Count}
}
