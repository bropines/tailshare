package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
)

var shellIntegration func(string) error

func isCLICommand(name string) bool {
	if name == "shell" || name == "share" || name == "share-text" || name == "share-link" || name == "share-files" {
		return shellIntegration != nil
	}
	switch name {
	case "acl", "rules", "nearby", "guest", "clip", "sync", "drive", "outbox", "partials", "send", "receive", "probe", "doctor", "peers", "whoami", "listen", "web", "stdio", "lan", "lan-addresses":
		return true
	}
	return false
}

const programHelp = `Usage:
  tailshare --version
  tailshare web                                    Temporary local browser UI
  tailshare shell install|status|remove             Windows Explorer menus
  tailshare share-files --stdin                     Windows GUI review (JSON paths)
  tailshare share-text|share-link --stdin          Windows GUI review (UTF-8)
  tailshare share -- ABSOLUTE_PATH...             Windows GUI review, no auto-send
  tailshare whoami [--lan PRIVATE_IP] [--qr NEW.png]
  tailshare peers [--lan PRIVATE_IP]
  tailshare acl show [--lan IP] | check FILE | apply [--lan IP] --sha256 HASH FILE
  tailshare rules create|list|remove|run ...
  tailshare drive project --peers IDs [--ttl 1h] SNAPSHOT  (Windows preview)
  tailshare drive mount --peers IDs [--ttl 1h] SNAPSHOT
  tailshare nearby bluetooth | advertise | usb [PRIVATE_IPV4]
  tailshare guest PRIVATE_IPV4 FILE
  tailshare clip send|paste|open PEER | history
  tailshare sync push --peer ID [--ac] [--network UUID] [--full] [--dry-run] DIR
  tailshare sync inbox --peer ID --accept --max-bytes N [--output NEW_DIR]
  tailshare sync exchange --peer ID [--ac] [--network UUID] --share NAME --accept --max-bytes N [--listen] [--delete] DIR
  tailshare sync history DIR
  tailshare sync restore --version ID DIR
  tailshare drive share --peers ID [--ttl 1h] DIR
  tailshare drive ls --peers ID
  tailshare drive dav --peers ID [--ttl 1h]
  tailshare drive project-folder --peers ID [--ttl 1h]
  tailshare drive pin --peers IDs --disk MiB SNAPSHOT
  tailshare drive offline PROFILE list|clear
  tailshare drive offline PROFILE remove SNAPSHOT
  tailshare drive offline PROFILE get SNAPSHOT NEW_PATH
  tailshare drive serve --peers IDs [--ttl 1h] FILE
  tailshare drive get --peers IDs [--basis OLD] SNAPSHOT NEW_PATH
  tailshare drive cat --peers IDs [--offset N --length N] SNAPSHOT
  tailshare outbox group|ungroup|add|list|run|retry|remove ...
  tailshare partials [--lan PRIVATE_IP] [--discard KEY | --clear]
  tailshare send --peer ID [options] text TEXT | link URL | file PATH...
  tailshare send --peer ID [options] text - | link - | file -
  tailshare send --peer ID [options] bundle PARTS.json|- [PATH...]
  tailshare send --peer ID [options] stream PATH | wifi -
  tailshare send --peer ID --size N [--name NAME] stream -
  tailshare receive --peer ID --accept --kind stream|wifi --stdout
  tailshare receive --peer ID --accept --kind text|link|file|image|batch [options]
  tailshare probe --peer ID [options]
  tailshare doctor --peer ID [--samples 1..10] [--archive NEW.zip] [--timeout 15s] [--lan IP | --quic]
  tailshare stdio                 NDJSON on stdin and stdout
  tailshare listen                interactive console
  tailshare lan-addresses | lan PRIVATE_IP

Send, receive and probe require an existing verified pin. Flags precede the kind.
  --lan PRIVATE_IP     select an explicit LAN profile instead of Tailscale
  --timeout 30m        network transfer and offer deadline (Go duration)
  --compress           enable block compression (both sides, default off)
  --eco                cap at two streams, skip optional compression
  --quic               try UDP over Tailscale, TCP fallback on timeout
  --prehash            compute SHA-256 before offering one file (send only)
  --progress           stream file progress as JSON lines on stderr (send/receive)
  --streams N          maximum parallel file streams, 1..32
  --name NAME          display name for file - or stream - (stdin.bin by default)
  --max-bytes N        upper bound on one accepted object
  --output PATH        receive a copy at a new path (file/image/batch), keep inbox
  --stdout             receive only, write raw payload instead of JSON (no batches)

A dash reads stdin. Only file - stages input. Streams have no resume.
Stream stdout precedes final integrity verification. Wi-Fi stdout contains secrets.
The default result is one JSON record on stdout. Errors go to stderr.`

var errUsage = errors.New("invalid arguments")

type cliOptions struct {
	samples                             int
	archive                             string
	quic, eco                           bool
	compress, compressSet               bool
	command, id, ip, kind, name, output string
	values                              []string
	streams                             int
	accept, raw, progress, prehash      bool
	maxBytes, streamSize                int64
	timeout                             time.Duration
}

func parseCLI(command string, args []string) (cliOptions, error) {
	o := cliOptions{command: command}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&o.quic, "quic", false, "")
	fs.BoolVar(&o.eco, "eco", false, "")
	fs.BoolVar(&o.compress, "compress", false, "")
	fs.StringVar(&o.id, "peer", "", "")
	fs.StringVar(&o.ip, "lan", "", "")
	fs.DurationVar(&o.timeout, "timeout", 30*time.Minute, "")
	if command == "doctor" {
		fs.IntVar(&o.samples, "samples", 3, "")
		fs.StringVar(&o.archive, "archive", "", "")
		o.timeout = 15 * time.Second
	} else if command != "probe" {
		fs.BoolVar(&o.progress, "progress", false, "")
		fs.IntVar(&o.streams, "streams", 0, "")
	}
	if command == "receive" {
		fs.StringVar(&o.kind, "kind", "", "")
		fs.BoolVar(&o.accept, "accept", false, "")
		fs.StringVar(&o.output, "output", "", "")
		fs.BoolVar(&o.raw, "stdout", false, "")
		fs.Int64Var(&o.maxBytes, "max-bytes", 1<<40, "")
	}
	if command == "send" {
		fs.BoolVar(&o.prehash, "prehash", false, "")
		fs.Int64Var(&o.streamSize, "size", 0, "")
		fs.StringVar(&o.name, "name", "", "")
	}
	if err := fs.Parse(args); err != nil {
		return o, errUsage
	}
	if o.quic && (!quicAvailable || o.ip != "") {
		return o, errUsage
	}
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	o.compressSet = explicit["compress"]
	if o.id == "" || strings.TrimSpace(o.id) != o.id || o.timeout <= 0 || explicit["lan"] && o.ip == "" || explicit["streams"] && (o.streams < 1 || o.streams > tailshare.StreamLimit) {
		return o, errUsage
	}
	switch command {
	case "send":
		if fs.NArg() < 2 {
			return o, errUsage
		}
		o.kind = fs.Arg(0)
		o.values = fs.Args()[1:]
		if explicit["prehash"] && (o.kind != "file" || len(o.values) != 1) {
			return o, errUsage
		}
		if explicit["size"] && o.kind != "stream" {
			return o, errUsage
		}
		switch o.kind {
		case "wifi":
			if len(o.values) != 1 || o.values[0] != "-" {
				return o, errUsage
			}
		case "stream":
			if len(o.values) != 1 || o.values[0] == "" || (o.values[0] == "-") != explicit["size"] || explicit["size"] && (o.streamSize <= 0 || o.streamSize > 1<<40) {
				return o, errUsage
			}
		case "text", "link":
			if len(o.values) != 1 {
				return o, errUsage
			}
		case "bundle":
			for _, p := range o.values[1:] {
				if p == "" || p == "-" {
					return o, errUsage
				}
			}
		case "file":
			for _, p := range o.values {
				if p == "" || p == "-" && len(o.values) > 1 {
					return o, errUsage
				}
			}
		default:
			return o, errUsage
		}
		if explicit["name"] && (o.kind != "file" && o.kind != "stream" || o.values[0] != "-" || !portablePart(o.name)) {
			return o, errUsage
		}
	case "receive":
		if explicit["output"] && (o.raw || strings.TrimSpace(o.output) == "" || o.kind == "text" || o.kind == "link") {
			return o, errUsage
		}
		if fs.NArg() != 0 || !o.accept || o.maxBytes < 0 || o.maxBytes > 1<<40 {
			return o, errUsage
		}
		switch o.kind {
		case "file", "image", "text", "link":
		case "wifi", "stream":
			if !o.raw || o.kind == "wifi" && explicit["max-bytes"] {
				return o, errUsage
			}
		case "batch":
			if o.raw {
				return o, errUsage
			}
		default:
			return o, errUsage
		}
	case "doctor":
		if fs.NArg() != 0 || o.samples < 1 || o.samples > 10 || explicit["archive"] && o.archive == "" {
			return o, errUsage
		}
	case "probe":
		if fs.NArg() != 0 {
			return o, errUsage
		}
	default:
		return o, errUsage
	}
	return o, nil
}

func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		return 2
	case errors.Is(err, tailshare.ErrUntrusted):
		return 3
	case errors.Is(err, tailshare.ErrRejected):
		return 4
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, tailshare.ErrExpired):
		return 5
	case errors.Is(err, context.Canceled):
		return 130
	default:
		return 1
	}
}

func (o cliOptions) route(ctx context.Context, api localAPI) (network, *lan.Adapter, error) {
	if o.ip != "" {
		a, err := lan.Open(o.ip)
		if err != nil {
			return network{}, nil, err
		}
		if !a.ValidPeer(o.id) {
			return network{}, nil, errUsage
		}
		return network{profile: lanProfile(o.ip)}, a, nil
	}
	if strings.HasPrefix(o.id, "lan:") {
		return network{}, nil, errUsage
	}
	init, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := api.Status(init)
	if err != nil {
		return network{}, nil, err
	}
	profile, ip, err := current(st)
	if err != nil {
		return network{}, nil, err
	}
	if _, err = peer(st, o.id); err != nil {
		return network{}, nil, err
	}
	return network{api, profile, ip}, nil, nil
}

func oneShot(ctx context.Context, api localAPI, command string, args []string, in io.Reader, out, diag io.Writer) error {
	o, err := parseCLI(command, args)
	if err != nil {
		return err
	}
	n, a, err := o.route(ctx, api)
	if err != nil {
		return err
	}
	dir, err := configDir(n.profile)
	if err != nil {
		return err
	}
	pins, err := openPins(dir)
	if err != nil {
		return err
	}
	pin := pins.get(o.id)
	if pin == "" {
		return tailshare.ErrUntrusted
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
	if err != nil {
		return err
	}
	if err := checkRuleBinding(ctx, n.profile, o.id, pin, tailshare.Fingerprint(cert)); err != nil {
		return err
	}
	prefs, err := loadSettings(dir)
	if err != nil {
		return err
	}
	if o.streams == 0 {
		o.streams = prefs.Streams
	}
	if !o.compressSet {
		o.compress = prefs.Compression
	}
	cfg := tailshare.Config{Authorize: profileACL(dir), Compression: o.compress, LowPower: o.eco || prefs.Eco, DisableFastFiles: o.prehash, Certificate: cert, Identify: n.identify, Dial: n.dial, ValidateReuse: n.validateReuse, MaxInboxBytes: prefs.Quota, BytesPerSecond: prefs.Rate, MaxStreams: o.streams, MarkFile: markDownload,
		Event: func(tailshare.Event) {},
		Pin: func(id string) string {
			if id != o.id {
				return ""
			}
			// A concurrent desktop process may revoke trust while stdin is staged.
			current, err := openPins(dir)
			if err != nil || current.get(id) != pin {
				return ""
			}
			return pin
		},
	}
	if o.progress {
		report, finish := progressSink(diag)
		defer finish()
		cfg.Event = report
	}
	if a != nil {
		cfg.Identify, cfg.Dial = a.Identify, a.Dial
		cfg.ValidateReuse = a.ValidateReuse
	}
	if o.command == "receive" {
		if o.output != "" {
			o.output, err = filepath.Abs(o.output)
			if err != nil {
				return err
			}
			if _, err := os.Lstat(o.output); err == nil {
				return fmt.Errorf("%s: %w", o.output, os.ErrExist)
			} else if !os.IsNotExist(err) {
				return err
			}
			if st, err := os.Stat(filepath.Dir(o.output)); err != nil || !st.IsDir() {
				return errors.New("output parent must be an existing directory")
			}
		}
		if o.kind == "stream" || o.kind == "wifi" {
			return o.receive(ctx, cfg, n, a, out, diag)
		}
		guard, err := lockInbox(dir)
		if err != nil {
			return err
		}
		defer guard.Close()
		cfg.ReceiveDir = filepath.Join(dir, "inbox")
		if err := os.MkdirAll(cfg.ReceiveDir, 0700); err != nil {
			return err
		}
		if st, err := os.Lstat(cfg.ReceiveDir); err != nil || !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
			return errors.New("inbox directory must be private")
		}
		return o.receive(ctx, cfg, n, a, out, diag)
	}
	// Sending must neither bind the receive port nor clean up another instance's inbox.
	if o.quic {
		pool := enableQUIC(n, &cfg)
		defer pool.Close()
	}
	e, err := tailshare.New(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
	if o.command == "doctor" {
		ctx, cancel := context.WithTimeout(ctx, o.timeout)
		defer cancel()
		report, probeErr := e.Doctor(ctx, o.id, o.samples)
		if o.archive != "" {
			if err := saveDoctor(o.archive, report); err != nil {
				return err
			}
		}
		if err := json.NewEncoder(out).Encode(report); err != nil {
			return err
		}
		return probeErr
	}
	state := "delivered"
	if o.command == "probe" {
		state = "ready"
		ctx, cancel := context.WithTimeout(ctx, o.timeout)
		defer cancel()
		err = e.Probe(ctx, o.id)
	} else {
		err = o.send(ctx, e, dir, in)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(uiMsg{"type": state, "peer": o.id})
}

// A pipe cannot be rewound for hashing or retry. Stage it in the private
// profile, never under a name supplied by the script or the remote device.
func stageInput(ctx context.Context, dir string, in io.Reader, limit int64) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".stdin-*")
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(f, io.LimitReader(contextReader{ctx, in}, limit+1))
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil && n > limit {
		err = tailshare.ErrFile
	}
	if err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func (o cliOptions) send(ctx context.Context, e *tailshare.Engine, dir string, in io.Reader) error {
	value := o.values[0]
	if o.kind == "stream" || o.kind == "wifi" {
		ctx, cancel := context.WithTimeout(ctx, o.timeout)
		defer cancel()
		if value == "-" {
			if closer, ok := in.(io.Closer); ok {
				stop := context.AfterFunc(ctx, func() { closer.Close() })
				defer stop()
			}
		}
		if o.kind == "wifi" {
			data, err := io.ReadAll(io.LimitReader(in, 2049))
			defer clear(data)
			if err != nil {
				return tailshare.ErrProtocol
			}
			w, err := tailshare.ParseWiFi(data)
			if err != nil {
				return err
			}
			return e.SendWiFi(ctx, o.id, w)
		}
		if value != "-" {
			f, st, err := openChecked(value, nil)
			if err != nil {
				return err
			}
			defer f.Close()
			in, o.name, o.streamSize = f, filepath.Base(value), st.Size()
		}
		if o.name == "" {
			o.name = "stdin.bin"
		}
		media, _, _ := strings.Cut(mime.TypeByExtension(strings.ToLower(filepath.Ext(o.name))), ";")
		if !strings.HasPrefix(media, "video/") && !strings.HasPrefix(media, "audio/") {
			media = "application/octet-stream"
		}
		return e.SendStream(ctx, o.id, o.name, media, o.streamSize, in)
	}
	if o.kind == "bundle" {
		if value == "-" {
			if closer, ok := in.(io.Closer); ok {
				stop := context.AfterFunc(ctx, func() { closer.Close() })
				defer stop()
			}
		}
		parts, err := readParts(value, in)
		if err != nil {
			return err
		}
		j, err := gatherBundle(o.id, o.values[1:], parts)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, o.timeout)
		defer cancel()
		return j.send(ctx, e)
	}
	if value == "-" {
		if closer, ok := in.(io.Closer); ok {
			stop := context.AfterFunc(ctx, func() { closer.Close() })
			defer stop()
		}
		if o.kind == "file" {
			f, err := stageInput(ctx, dir, in, 1<<40)
			if err != nil {
				return err
			}
			defer os.Remove(f.Name())
			defer f.Close()
			if o.name == "" {
				o.name = "stdin.bin"
			}
			ctx, cancel := context.WithTimeout(ctx, o.timeout)
			defer cancel()
			return e.SendOpenFile(ctx, o.id, f, o.name, "")
		}
		data, err := io.ReadAll(io.LimitReader(in, 64<<10+1))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		value = string(data)
		if o.kind == "link" {
			value = strings.TrimSuffix(strings.TrimSuffix(value, "\n"), "\r")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	switch o.kind {
	case "text":
		if err := validateText(value); err != nil {
			return err
		}
		return e.SendText(ctx, o.id, value)
	case "link":
		return e.SendLink(ctx, o.id, value)
	default:
		j, err := gather(o.id, o.values, true)
		if err != nil {
			return err
		}
		return j.send(ctx, e)
	}
}

func (o cliOptions) receive(parent context.Context, cfg tailshare.Config, n network, a *lan.Adapter, out, diag io.Writer) error {
	ctx, cancel := context.WithTimeout(parent, o.timeout)
	defer cancel()
	cfg.AllowWiFi = o.kind == "wifi"
	if o.kind == "stream" {
		cfg.ConsumeStream = func(streamCtx context.Context, ev tailshare.Event, r io.Reader) error {
			_, err := io.CopyN(out, contextReader{streamCtx, r}, ev.Total)
			return err
		}
	}
	events := make(chan tailshare.Event, 64)
	ack := make(chan struct{}, 1)
	cfg.OnDelivered = func(id string) {
		if id == o.id {
			select {
			case ack <- struct{}{}:
			default:
			}
		}
	}
	report := cfg.Event
	cfg.Event = func(ev tailshare.Event) {
		if ev.Type == "progress" {
			if report != nil {
				report(ev)
			}
			return
		}
		select {
		case events <- ev:
		default:
			cancel()
		}
	}
	l, e, err := listenAndOpen(n, a, net.Listen, cfg)
	if err != nil {
		return err
	}
	defer l.Close()
	if o.quic {
		dual, err := listenQUIC(l, cfg, o.id)
		if err != nil {
			e.Close()
			return err
		}
		l = dual
		defer dual.Close()
	}
	defer e.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- e.Serve(l) }()
	if o.progress {
		fmt.Fprintln(diag, `{"type":"listening"}`)
	} else {
		fmt.Fprintln(diag, "TailShare: listening")
	}
	var accepted string
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-stopped:
			if err == nil {
				return tailshare.ErrClosed
			}
			return err
		case ev := <-events:
			if ev.Type == "offer" {
				if accepted != "" || !o.allowed(ev) {
					_ = e.Reject(ev.ID)
					continue
				}
				if err := consumeRule(ctx); err != nil {
					_ = e.Reject(ev.ID)
					return err
				}
				if err := e.Accept(ev.ID); err != nil {
					return err
				}
				accepted = ev.ID
				continue
			}
			if accepted == "" || ev.ID != accepted {
				continue
			}
			if ev.Type == "expired" {
				return tailshare.ErrExpired
			}
			if ev.Type != "received" {
				return fmt.Errorf("transfer %s", ev.Type)
			}
			// Permit a final finish poll even if the transfer completed just
			// after a verifying response. Only one object can be accepted here.
			grace := time.NewTimer(10 * time.Second)
			defer grace.Stop()
			select {
			case <-ack:
			case <-grace.C:
				return fmt.Errorf("received locally (path %q), delivery receipt not confirmed", ev.Path)
			case <-parent.Done():
				return parent.Err()
			}
			if o.quic {
				drainQUIC(parent, l)
			}
			e.Close()
			if o.output != "" {
				save := export
				if ev.Kind == "batch" {
					save = exportBatch
				}
				if err := save(ev.Path, o.output); err != nil {
					return fmt.Errorf("delivery complete, retained %q, export failed: %w", ev.Path, err)
				}
				data := eventMessage(ev)
				data["path"], data["mime"], data["output"] = ev.Path, ev.MIME, o.output
				return json.NewEncoder(out).Encode(data)
			}
			return emitReceived(out, ev, o.raw)
		}
	}
}

func (o cliOptions) allowed(ev tailshare.Event) bool {
	return o.accept && ev.PeerID == o.id && ev.Kind == o.kind && ev.Total >= 0 && ev.Total <= o.maxBytes
}

func emitReceived(out io.Writer, ev tailshare.Event, raw bool) error {
	if !raw {
		data := eventMessage(ev)
		if ev.Path != "" {
			data["path"] = ev.Path
			data["mime"] = ev.MIME
		}
		return json.NewEncoder(out).Encode(data)
	}
	switch ev.Kind {
	case "stream":
		return nil
	case "wifi":
		if ev.WiFi == nil {
			return tailshare.ErrProtocol
		}
		return json.NewEncoder(out).Encode(ev.WiFi)
	case "text", "link":
		value := ev.Text + ev.URL
		n, err := io.WriteString(out, value)
		if err == nil && n != len(value) {
			return io.ErrShortWrite
		}
		return err
	case "image", "file":
		f, _, err := openChecked(ev.Path, nil)
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, f, ev.Total)
		closeErr := f.Close()
		if err != nil {
			return fmt.Errorf("stdout failed, retained %q: %w", ev.Path, err)
		}
		if closeErr != nil {
			return closeErr
		}
		return os.Remove(ev.Path)
	default:
		return errUsage
	}
}
