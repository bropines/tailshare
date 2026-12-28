package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
)

func isCLICommand(name string) bool {
	switch name {
	case "send", "receive", "probe", "peers", "whoami", "listen", "stdio", "lan", "lan-addresses":
		return true
	}
	return false
}

const programHelp = `Usage:
  tailshare --version
  tailshare whoami [--lan PRIVATE_IP] [--qr NEW.png]
  tailshare peers [--lan PRIVATE_IP]
  tailshare send --peer ID [options] text TEXT | link URL | file PATH...
  tailshare send --peer ID [options] text - | link - | file -
  tailshare receive --peer ID --accept --kind text|link|file|image|batch [options]
  tailshare probe --peer ID [options]
  tailshare stdio                 NDJSON on stdin and stdout
  tailshare listen                interactive console
  tailshare lan-addresses | lan PRIVATE_IP

Send, receive and probe require an existing verified pin. Flags precede the kind.
  --lan PRIVATE_IP     select an explicit LAN profile instead of Tailscale
  --timeout 30m        network transfer and offer deadline (Go duration)
  --progress           stream file progress as JSON lines on stderr (send/receive)
  --streams N          maximum parallel file streams, 1..32
  --name NAME          display name for file - (stdin.bin by default)
  --max-bytes N        upper bound on one accepted object
  --output PATH        receive a copy at a new path (file/image/batch), keep inbox
  --stdout             receive only, write raw payload instead of JSON (no batches)

A dash reads stdin. Binary input is staged privately until the send finishes.
The default result is one JSON record on stdout. Errors go to stderr.`

var errUsage = errors.New("invalid arguments")

type cliOptions struct {
	command, id, ip, kind, name, output string
	values                              []string
	streams                             int
	accept, raw, progress               bool
	maxBytes                            int64
	timeout                             time.Duration
}

func parseCLI(command string, args []string) (cliOptions, error) {
	o := cliOptions{command: command}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.id, "peer", "", "")
	fs.StringVar(&o.ip, "lan", "", "")
	fs.DurationVar(&o.timeout, "timeout", 30*time.Minute, "")
	if command != "probe" {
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
		fs.StringVar(&o.name, "name", "", "")
	}
	if err := fs.Parse(args); err != nil {
		return o, errUsage
	}
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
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
		switch o.kind {
		case "text", "link":
			if len(o.values) != 1 {
				return o, errUsage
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
		if explicit["name"] && (o.kind != "file" || o.values[0] != "-" || !portablePart(o.name)) {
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
		case "batch":
			if o.raw {
				return o, errUsage
			}
		default:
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
	prefs, err := loadSettings(dir)
	if err != nil {
		return err
	}
	if o.streams == 0 {
		o.streams = prefs.Streams
	}
	cfg := tailshare.Config{Certificate: cert, Identify: n.identify, Dial: n.dial, ValidateReuse: n.validateReuse, MaxInboxBytes: prefs.Quota, BytesPerSecond: prefs.Rate, MaxStreams: o.streams, MarkFile: markDownload,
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
	e, err := tailshare.New(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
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
