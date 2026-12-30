package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/bropines/tailshare/lan"
)

func runNearby(ctx context.Context, args []string) error {
	return nearbyCommand(ctx, args, os.Stdout, bluezSession, usbAddresses, func(ip string) error {
		return runLAN(ctx, ip, os.Stdin, os.Stdout)
	})
}

func nearbyCommand(ctx context.Context, args []string, out io.Writer, session func(context.Context, string, time.Duration) ([]byte, error), list func(context.Context) (map[string]string, error), open func(string) error) error {
	switch {
	case len(args) == 1 && args[0] == "advertise":
		fmt.Fprintln(out, "Requesting a public TailShare Bluetooth beacon for up to 30 seconds.")
		data, err := session(ctx, "menu advertise\nuuids "+nearbyUUID+"\ntimeout 30\nback\nadvertise broadcast\n", 30*time.Second)
		if err != nil {
			return err
		}
		if !strings.Contains(string(data), "Advertising object registered") {
			return errors.New("BlueZ did not confirm beacon registration")
		}
		return nil
	case len(args) == 1 && args[0] == "bluetooth":
		data, err := session(ctx, "menu scan\nuuids "+nearbyUUID+"\nback\nscan le\n", 8*time.Second)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "Unverified TailShare Bluetooth beacons:")
		for _, row := range bluetoothSightings(string(data), func(addr string) string {
			info, err := session(ctx, "info "+addr+"\n", 250*time.Millisecond)
			if err != nil {
				return ""
			}
			return string(info)
		}) {
			fmt.Fprintln(out, row)
		}
		return nil
	case (len(args) == 1 || len(args) == 2) && args[0] == "usb":
		ips, err := list(ctx)
		if err != nil {
			return err
		}
		if len(args) == 2 {
			if _, ok := ips[args[1]]; !ok {
				return errors.New("select a listed local USB IPv4 address")
			}
			return open(args[1])
		}
		if len(ips) == 0 {
			return errors.New("no active USB network interface with a private LAN address found")
		}
		for ip, name := range ips {
			fmt.Fprintf(out, "%s %q\n", ip, name)
		}
		return nil
	default:
		return errors.New("usage: nearby bluetooth | nearby advertise | nearby usb [local-private-ipv4]")
	}
}

const nearbyUUID = "ab3f0905-13cf-4da4-808d-f30c51ca4cb7"

// Keep the same BlueZ client alive for the lifetime of the advertisement or scan.
func bluezSession(ctx context.Context, script string, duration time.Duration) ([]byte, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("Bluetooth discovery requires Linux with BlueZ")
	}
	ctx, cancel := context.WithTimeout(ctx, duration+3*time.Second)
	defer cancel()
	if strings.HasPrefix(script, "info ") {
		ctx, cancel := context.WithTimeout(ctx, duration)
		defer cancel()
		return exec.CommandContext(ctx, "bluetoothctl", "info", strings.TrimSpace(strings.TrimPrefix(script, "info "))).Output()
	}
	cmd := exec.CommandContext(ctx, "bluetoothctl")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	var buf strings.Builder
	cmd.Stdout = &buf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(stdin, script); err != nil {
		cancel()
		cmd.Wait()
		return nil, err
	}
	stop := time.AfterFunc(duration, func() { io.WriteString(stdin, "quit\n"); stdin.Close() })
	defer stop.Stop()
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("BlueZ failed: %w", err)
	}
	data := buf.String()
	for _, failure := range []string{"Failed to", "Invalid command", "No default controller available", "not available"} {
		for line := range strings.SplitSeq(data, "\n") {
			if !bluezEvent.MatchString(bluezColor.ReplaceAllString(line, "")) && strings.Contains(line, failure) {
				return nil, errors.New("BlueZ discovery unavailable, check the controller, version and permissions")
			}
		}
	}
	return []byte(data), nil
}

var bluezColor = regexp.MustCompile("\x1b" + `\[[0-9;]*[mK]`)
var bluezEvent = regexp.MustCompile(`\[(NEW|CHG)\] Device ((?:[0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2})(?: (.*))?$`)

// BlueZ merges clients' scan filters. Verify the service even on filtered scans.
func bluetoothSightings(data string, lookup func(string) string) []string {
	var rows []string
	names := map[string]string{}
	var candidates []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(data, "\n") {
		m := bluezEvent.FindStringSubmatch(strings.TrimSpace(bluezColor.ReplaceAllString(line, "")))
		if m == nil {
			continue
		}
		addr, label := strings.ToUpper(m[2]), m[3]
		if m[1] == "NEW" || strings.HasPrefix(label, "RSSI:") {
			if _, ok := names[addr]; !ok && len(candidates) < 12 {
				candidates = append(candidates, addr)
				names[addr] = ""
			}
			if m[1] == "NEW" {
				names[addr] = label
			}
			continue
		}
		if !strings.HasPrefix(label, "UUIDs:") || !strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(label, "UUIDs:")), nearbyUUID) {
			continue
		}
		if !seen[addr] {
			seen[addr] = true
			rows = append(rows, fmt.Sprintf("%s %q", addr, names[addr]))
			if len(rows) == 128 {
				break
			}
		}
	}
	// New devices can have UUIDs in the initial properties without a CHG event.
	for _, addr := range candidates {
		if seen[addr] || len(rows) >= 128 {
			continue
		}
		for line := range strings.SplitSeq(lookup(addr), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "UUID:") && strings.Contains(strings.ToLower(line), nearbyUUID) {
				rows = append(rows, fmt.Sprintf("%s %q", addr, names[addr]))
				break
			}
		}
	}
	return rows
}

func usbAddresses(ctx context.Context) (map[string]string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	usb, err := usbInterfaces(ctx, interfaces)
	if err != nil {
		return nil, err
	}
	result := map[string]string{}
	seen := map[string]bool{}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return nil, err
		}
		for _, addr := range addrs {
			p, err := netip.ParsePrefix(addr.String())
			if err != nil || !p.Addr().Is4() {
				continue
			}
			ip := p.Addr().String()
			if seen[ip] {
				delete(result, ip)
				continue
			}
			seen[ip] = true
			if !usb[iface.Index] || iface.Flags&net.FlagBroadcast == 0 || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
				continue
			}
			if _, err := lan.FromPrefix(p); err == nil {
				result[ip] = iface.Name
			}
		}
	}
	return result, nil
}
