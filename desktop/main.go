// TailShare desktop supports interactive, streaming and one-shot commands.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
	"tailscale.com/client/local"
)

const help = `Commands:
  peers
  pin <peer-id> <verified-sha256>
  unpin <peer-id>                 (closes this session)
  probe <peer-id>
  send <peer-id> <link>
  text <peer-id> <message>
  clipboard <peer-id>              (read once and send as text)
  clipboard-image <peer-id>       (Windows PNG or bitmap)
  folder <peer-id> <directory>     (direct directory transfer)
  zip <peer-id> <directory>        (legacy archive up to 2 GiB)
  settings [<quota-bytes> <upload-bytes/s> [<streams>]]  (restart to apply)
  file <peer-id> <path> [<path> ...]    (double quote paths with spaces)
  copy <received-id>
  save <received-id> <new-path>
  queue | retry [out-ID] | clear
  pause <offer-id|out-ID>
  discard <offer-id|out-ID>
  cancel                          (all outgoing and queued operations)
  cancel <offer-id>               (incoming operation)
  accept <offer-id>
  reject <offer-id>
  quit`

var launchDesktop func()
var launchShare func([]string) error
var launchDraft func(string, io.Reader) error

var storageRoot string
var storageErr error

func trayLaunch() bool {
	return runtime.GOOS == "windows" && len(os.Args) == 2 && os.Args[1] == "--tray"
}

func main() {
	if storageErr != nil {
		fmt.Fprintln(os.Stderr, "TailShare portable:", storageErr)
		if (len(os.Args) == 1 || trayLaunch()) && launchDesktop != nil {
			launchDesktop()
			return
		}
		os.Exit(1)
	}
	if (len(os.Args) == 1 || trayLaunch()) && launchDesktop != nil {
		launchDesktop()
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	switch {
	case len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "version"):
		revision := "dev"
		if info, ok := debug.ReadBuildInfo(); ok {
			if info.Main.Version != "" && info.Main.Version != "(devel)" {
				revision = info.Main.Version
			}
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" && len(s.Value) >= 12 {
					revision = s.Value[:12]
				}
				if s.Key == "vcs.modified" && s.Value == "true" {
					revision += "-dirty"
				}
			}
		}
		fmt.Printf("TailShare 1.0.0-beta.1 %s (%s/%s, %s)\n", revision, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return
	case len(os.Args) == 2 && (os.Args[1] == "--help" || os.Args[1] == "help" || os.Args[1] == "-h"):
		fmt.Println(programHelp)
		return
	case len(os.Args) == 3 && (os.Args[2] == "--help" || os.Args[2] == "-h") && isCLICommand(os.Args[1]):
		fmt.Println(programHelp)
		return
	case isBrowserLaunch(os.Args[1:]):
		err = runBrowser(ctx, os.Args[1:])
	case len(os.Args) == 2 && os.Args[1] == "browser-host":
		err = runBrowser(ctx, nil)
	case len(os.Args) > 1 && os.Args[1] == "acl":
		err = aclCLI(ctx, &local.Client{}, os.Args[2:], os.Stdout)
	case len(os.Args) > 1 && os.Args[1] == "rules":
		err = runRules(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "nearby":
		err = runNearby(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "guest":
		err = runGuest(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "clip":
		err = runClip(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "sync":
		err = runSync(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "drive":
		err = runDrive(ctx, &local.Client{}, os.Args[2:], os.Stdout)
	case len(os.Args) > 1 && os.Args[1] == "outbox":
		err = runOutbox(ctx, os.Args[2:])
	case len(os.Args) > 1 && (os.Args[1] == "partials" || os.Args[1] == "peers" || os.Args[1] == "whoami"):
		err = inspectProfile(ctx, &local.Client{}, os.Args[1], os.Args[2:], os.Stdout)
	case len(os.Args) > 1 && (os.Args[1] == "send" || os.Args[1] == "receive" || os.Args[1] == "probe" || os.Args[1] == "doctor"):
		err = oneShot(ctx, &local.Client{}, os.Args[1], os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	case len(os.Args) == 2 && os.Args[1] == "web":
		err = runWeb(ctx, os.Stdout)
	case len(os.Args) == 2 && (os.Args[1] == "ui" || os.Args[1] == "stdio"):
		err = runUI(ctx, &local.Client{}, os.Stdin, os.Stdout)
	case len(os.Args) == 2 && os.Args[1] == "lan-addresses":
		for _, ip := range lan.Addresses() {
			fmt.Println(ip)
		}
		return
	case len(os.Args) == 3 && os.Args[1] == "lan":
		err = runLAN(ctx, os.Args[2], os.Stdin, os.Stdout)
	case len(os.Args) == 1 || len(os.Args) == 2 && os.Args[1] == "listen":
		err = run(ctx, &local.Client{}, os.Stdin, os.Stdout)
	case len(os.Args) == 3 && (os.Args[1] == "share-text" || os.Args[1] == "share-link" || os.Args[1] == "share-files") && os.Args[2] == "--stdin" && launchDraft != nil:
		err = launchDraft(strings.TrimPrefix(os.Args[1], "share-"), os.Stdin)
	case len(os.Args) >= 2 && os.Args[1] == "share" && launchShare != nil:
		err = launchShare(os.Args[2:])
	case len(os.Args) == 3 && os.Args[1] == "shell" && shellIntegration != nil:
		err = shellIntegration(os.Args[2])
	default:
		err = errUsage
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "TailShare: %q\n", err.Error())
		if errors.Is(err, errUsage) {
			fmt.Fprintln(os.Stderr, programHelp)
		}
		os.Exit(exitCode(err))
	}
}

func configDir(profile string) (string, error) {
	dir, err := os.UserConfigDir()
	if storageRoot != "" {
		dir, err = storageRoot, nil
	} else if runtime.GOOS == "windows" {
		dir, err = os.Getenv("LOCALAPPDATA"), nil
	}
	if err != nil || !filepath.IsAbs(dir) {
		return "", errors.New("missing private config directory")
	}
	if storageRoot == "" {
		dir = filepath.Join(dir, "TailShare")
	}
	dir = filepath.Join(dir, profile)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return "", errors.New("profile directory is not private")
	}
	return dir, nil
}

type console struct {
	lanAdapter *lan.Adapter
	network
	out     io.Writer
	pins    *pinStore
	engine  *tailshare.Engine
	result  chan result
	workers sync.WaitGroup
	dir     string
	scheduler
	selfPin string

	history      []tailshare.Event
	lastProgress map[string]time.Time
	notify       func(string)
}

func run(ctx context.Context, api localAPI, in io.Reader, out io.Writer) error {
	initCtx, done := context.WithTimeout(ctx, 5*time.Second)
	s, err := api.Status(initCtx)
	done()
	if err != nil {
		return err
	}
	profile, ip, err := current(s)
	if err != nil {
		return err
	}
	return runConsole(ctx, network{api, profile, ip}, nil, string(s.Self.ID), s.Self.HostName, in, out)
}

func lanProfile(ip string) string { return "lan-" + ip }

func runLAN(ctx context.Context, ip string, in io.Reader, out io.Writer) error {
	a, err := lan.Open(ip)
	if err != nil {
		return err
	}
	return runConsole(ctx, network{profile: lanProfile(ip)}, a, a.ID(), "TailShare", in, out)
}

// New recovers interrupted writes in the inbox. Claim the endpoint first so
// a second desktop process cannot mistake active transfers for stale ones.
func listenAndOpen(n network, a *lan.Adapter, listen func(string, string) (net.Listener, error), cfg tailshare.Config) (net.Listener, *tailshare.Engine, error) {
	if cfg.ValidateReuse == nil {
		cfg.ValidateReuse = n.validateReuse
	}
	if a != nil {
		cfg.ValidateReuse = a.ValidateReuse
	}
	var listener net.Listener
	var err error
	if a != nil {
		listener, err = a.Listen()
	} else {
		listener, err = listen("tcp", netip.AddrPortFrom(n.selfIP, tailshare.Port).String())
	}
	if err != nil {
		return nil, nil, err
	}
	engine, err := tailshare.New(cfg)
	if err != nil {
		_ = listener.Close()
		return nil, nil, err
	}
	return listener, engine, nil
}

func runConsole(ctx context.Context, n network, a *lan.Adapter, selfID, host string, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dir, err := configDir(n.profile)
	if err != nil {
		return err
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
	if err != nil {
		return err
	}
	pins, err := openPins(dir)
	if err != nil {
		return err
	}
	identify, dial := n.identify, n.dial
	if a != nil {
		identify, dial = a.Identify, a.Dial
	}
	guard, err := lockInbox(dir)
	if err != nil {
		return err
	}
	defer guard.Close()
	inbox := filepath.Join(dir, "inbox")
	if err := os.MkdirAll(inbox, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(inbox); err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return errors.New("inbox directory must be private")
	}
	prefs, err := loadSettings(dir)
	if err != nil {
		return err
	}
	events := make(chan tailshare.Event, 128)
	listener, engine, err := listenAndOpen(n, a, net.Listen, tailshare.Config{Authorize: profileACL(dir),
		MarkFile: markDownload, MaxInboxBytes: prefs.Quota, BytesPerSecond: prefs.Rate, Compression: prefs.Compression, LowPower: prefs.Eco, MaxStreams: prefs.Streams, ReceiveDir: inbox, Certificate: cert, Identify: identify, Dial: dial, Pin: pins.get,
		Event: func(e tailshare.Event) {
			if e.Type == "progress" && len(events) > 32 {
				return
			}
			select {
			case events <- e:
			default:
				if e.Type != "progress" {
					cancel()
				}
			}
		},
	})
	if err != nil {
		return err
	}
	defer listener.Close()
	if a != nil {
		go func() {
			if err := a.Respond(ctx, host, tailshare.Fingerprint(cert)); err != nil {
				fmt.Fprintf(os.Stderr, "LAN discovery unavailable (%q), use manual LAN IDs.\n", err.Error())
			}
		}()
	}
	stopped := make(chan error, 1)
	go func() { stopped <- engine.Serve(listener) }()
	notify, closeTray := startTray(cancel, tailshare.Fingerprint(cert))
	defer closeTray()
	fmt.Fprintf(out, "TailShare\nNode %q (%q)\nListening %s\nSHA-256 %s\nInbox %q\n%s\n", selfID, host, listener.Addr(), tailshare.Fingerprint(cert), inbox, help)
	lines := make(chan string)
	scanned := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(in)
		sc.Buffer(nil, 128<<10)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
		scanned <- sc.Err()
	}()
	c := console{lanAdapter: a, notify: notify, network: n, out: out, pins: pins, engine: engine, selfPin: tailshare.Fingerprint(cert), result: make(chan result, 5), dir: dir}
	defer func() { cancel(); c.cancelAll(); engine.Close(); c.workers.Wait() }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-stopped:
			return err
		case err := <-scanned:
			return err
		case line := <-lines:
			args, err := parseLine(line)
			if err != nil {
				fmt.Fprintln(out, err)
				continue
			}
			stop, err := c.command(ctx, args)
			if err != nil {
				fmt.Fprintf(out, "Error: %q\n", err.Error())
			}
			if stop {
				return nil
			}
		case event := <-events:
			c.onEvent(event)
		case msg := <-c.result:
			c.finish(ctx, msg)
		}
	}
}

func (c *console) command(ctx context.Context, args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	cmd := args[0]
	if cmd == "cancel" && len(args) == 1 {
		if len(c.running) == 0 {
			return false, errors.New("no active operation")
		}
		c.cancelAll()
		return false, nil
	}
	if cmd == "settings" && (len(args) == 1 || len(args) == 3 || len(args) == 4) {
		prefs, err := loadSettings(c.dir)
		if err != nil {
			return false, err
		}
		if len(args) >= 3 {
			prefs.Quota, err = strconv.ParseInt(args[1], 10, 64)
			if err != nil {
				return false, err
			}
			prefs.Rate, err = strconv.ParseInt(args[2], 10, 64)
			if err != nil {
				return false, err
			}
			if len(args) == 4 {
				prefs.Streams, err = strconv.Atoi(args[3])
				if err != nil {
					return false, err
				}
			}
			if err = prefs.save(c.dir); err != nil {
				return false, err
			}
			fmt.Fprintln(c.out, "Saved. Restart to apply.")
		}
		fmt.Fprintf(c.out, "Configured inbox quota %d bytes, upload %d bytes/s (0 = unlimited), streams %d (0 = auto).\n", prefs.Quota, prefs.Rate, prefs.Streams)
		return false, nil
	}
	if cmd == "quit" {
		return true, nil
	}
	if cmd == "unpin" && len(args) == 2 {
		if c.pins.get(args[1]) == "" {
			return false, errors.New("peer has no pin")
		}
		if err := c.pins.update(args[1], ""); err != nil {
			return false, err
		}
		fmt.Fprintln(c.out, "Removed pin. Closing session.")
		return true, nil
	}
	if cmd == "reject" && len(args) == 2 {
		return false, c.engine.Reject(args[1])
	}
	if a := c.lanAdapter; a != nil {
		switch {
		case cmd == "peers":
			peers, err := a.Discover(ctx)
			if err != nil {
				return false, err
			}
			for _, p := range peers {
				fmt.Fprintf(c.out, "%q %q unverified=%s pin=%s\n", p.ID, p.Name, p.Fingerprint, c.pins.get(p.ID))
			}
			return false, nil
		case cmd == "pin" && len(args) == 3:
			if !a.ValidPeer(args[1]) || strings.EqualFold(args[2], c.selfPin) {
				return false, errors.New("invalid LAN peer or local fingerprint")
			}
			if err := c.pins.update(args[1], strings.ToLower(args[2])); err != nil {
				return false, err
			}
			fmt.Fprintln(c.out, "Pinned.")
			return false, nil
		case cmd == "accept" && len(args) == 2:
			return false, c.engine.Accept(args[1])
		default:
			return false, c.transfer(ctx, args)
		}
	}
	if cmd == "peers" || cmd == "pin" || cmd == "accept" {
		s, err := c.status(ctx)
		if err != nil {
			return false, err
		}
		switch {
		case cmd == "peers":
			var rows []string
			for _, p := range s.Peer {
				if p == nil || p.ID == "" || p.Expired {
					continue
				}
				rows = append(rows, fmt.Sprintf("%q %q online=%t pin=%s", p.ID, p.HostName, p.Online, c.pins.get(string(p.ID))))
			}
			sort.Strings(rows)
			for _, row := range rows {
				fmt.Fprintln(c.out, row)
			}
			return false, nil
		case cmd == "pin" && len(args) == 3:
			if _, err := peer(s, args[1]); err != nil {
				return false, err
			}
			if strings.EqualFold(args[2], c.selfPin) {
				return false, errors.New("that is your own fingerprint")
			}
			if err := c.pins.update(args[1], strings.ToLower(args[2])); err != nil {
				return false, err
			}
			fmt.Fprintln(c.out, "Pinned.")
			return false, nil
		case cmd == "accept" && len(args) == 2:
			return false, c.engine.Accept(args[1])
		}
	}
	return false, c.transfer(ctx, args)
}
