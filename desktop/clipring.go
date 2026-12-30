package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"tailscale.com/client/local"
)

// Only manually captured entries live here. Never append received data.
type clipRing [10]string

func (r *clipRing) add(value string) error {
	if err := validateText(value); err != nil {
		return err
	}
	end := len(r) - 1
	for i, v := range r {
		if v == value {
			end = i
			break
		}
	}
	copy(r[1:end+1], r[:end])
	r[0] = value
	return nil
}

func clipKind(value string) string {
	switch linkScheme(value) {
	case "http", "https":
		return "link"
	}
	return "text"
}

func sendClip(ctx context.Context, peer, kind, value string) error {
	if err := validateText(value); err != nil {
		return err
	}
	if kind == "" {
		kind = clipKind(value)
	}
	if kind == "link" && clipKind(value) != "link" {
		return errors.New("expected an HTTP(S) URL")
	}
	return oneShot(ctx, &local.Client{}, "send", []string{"--peer", peer, kind, "-"}, strings.NewReader(value), os.Stdout, os.Stderr)
}

func browseClip(value string) error {
	if hostBrowse != nil {
		return hostBrowse(value)
	}
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("/usr/bin/open", value).Run()
	case "linux":
		return exec.Command("xdg-open", value).Run()
	}
	return errors.New("no browser launcher available")
}

// A fresh code prevents queued input (including a piped yes) from authorizing
// a remote action before its payload is visible. Escape terminal controls.
func reviewClip(ctx context.Context, action, peer, value string, out io.Writer, read func() (string, error), paste, browse func(string) error) error {
	if err := validateText(value); err != nil {
		return err
	}
	apply := paste
	switch action {
	case "open":
		if clipKind(value) != "link" {
			return errors.New("only HTTP(S) URLs can be opened")
		}
		apply = browse
	case "paste":
	default:
		return errUsage
	}
	code := rand.Text()[:6]
	if _, err := fmt.Fprintf(out, "From %q\n%q\nType %s to %s, or Enter to decline: ", peer, value, code, action); err != nil {
		return err
	}
	reply, err := read()
	if err != nil {
		return err
	}
	if reply != code {
		return errors.New("declined locally")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return apply(value)
}

func readClipLine(ctx context.Context, scanner *bufio.Scanner) (string, error) {
	// main catches SIGINT. Let it cancel even while waiting for terminal input.
	done := make(chan bool, 1)
	go func() { done <- scanner.Scan() }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case ok := <-done:
		if ok {
			return scanner.Text(), nil
		}
		if err := scanner.Err(); err != nil {
			return "", err
		}
		return "", io.EOF
	}
}

func runClip(ctx context.Context, args []string) error {
	scanner := bufio.NewScanner(os.Stdin)
	read := func() (string, error) { return readClipLine(ctx, scanner) }
	if len(args) == 1 && args[0] == "history" {
		return clipHistory(ctx, read, os.Stderr)
	}
	if len(args) < 2 || len(args) > 3 || args[1] == "" || strings.TrimSpace(args[1]) != args[1] {
		return errUsage
	}
	action, peer := args[0], args[1]
	kind := ""
	if len(args) == 3 {
		kind = args[2]
		if kind != "text" && kind != "link" {
			return errUsage
		}
	}
	switch action {
	case "send":
		value, err := readClip()
		if err != nil {
			return err
		}
		return sendClip(ctx, peer, kind, value)
	case "open":
		if kind != "" {
			return errUsage
		}
		kind = "link"
	case "paste":
		if kind == "" {
			kind = "text"
		}
	default:
		return errUsage
	}
	var payload strings.Builder
	opts := []string{"--peer", peer, "--accept", "--kind", kind, "--max-bytes", "65536", "--stdout"}
	if err := oneShot(ctx, &local.Client{}, "receive", opts, nil, &payload, os.Stderr); err != nil {
		return err
	}
	return reviewClip(ctx, action, peer, payload.String(), os.Stderr, read, writeClip, browseClip)
}

func clipHistory(ctx context.Context, read func() (string, error), out io.Writer) error {
	var ring clipRing
	fmt.Fprintln(out, "capture | list | show N | copy N | send N PEER | clear | quit")
	for {
		fmt.Fprint(out, "clip> ")
		line, err := read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch line {
		case "quit":
			return nil
		case "clear":
			clear(ring[:])
		case "capture":
			var value string
			value, err = readClip()
			if err == nil {
				err = ring.add(value)
			}
		case "list":
			for i, v := range ring {
				if v != "" {
					fmt.Fprintf(out, "%d %s %d bytes\n", i+1, clipKind(v), len(v))
				}
			}
		default:
			fields := strings.Fields(line)
			if len(fields) < 2 {
				fmt.Fprintln(out, "invalid command")
				continue
			}
			n, e := strconv.Atoi(fields[1])
			if e != nil || n < 1 || n > len(ring) || ring[n-1] == "" {
				fmt.Fprintln(out, "unknown entry")
				continue
			}
			v := ring[n-1]
			switch {
			case len(fields) == 2 && fields[0] == "show":
				fmt.Fprintf(out, "%q\n", v)
			case len(fields) == 2 && fields[0] == "copy":
				err = writeClip(v)
			case len(fields) == 3 && fields[0] == "send":
				err = sendClip(ctx, fields[2], "", v)
			default:
				err = errUsage
			}
		}
		if err != nil {
			fmt.Fprintf(out, "error: %q\n", err.Error())
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}
