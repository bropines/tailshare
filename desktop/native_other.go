//go:build !windows

package main

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func startTray(context.CancelFunc, string) (func(string), func()) { return func(string) {}, func() {} }

func clipboardCmd(ctx context.Context, write bool) (*exec.Cmd, error) {
	if runtime.GOOS == "darwin" {
		if write {
			return exec.CommandContext(ctx, "/usr/bin/pbcopy"), nil
		}
		return exec.CommandContext(ctx, "/usr/bin/pbpaste"), nil
	}
	for _, pair := range [][2][]string{
		{{"wl-paste", "--type", "text", "--no-newline"}, {"wl-copy"}},
		{{"xclip", "-selection", "clipboard", "-o"}, {"xclip", "-selection", "clipboard", "-i"}},
		{{"xsel", "--clipboard", "--output"}, {"xsel", "--clipboard", "--input"}},
	} {
		args := pair[0]
		if write {
			args = pair[1]
		}
		if _, err := exec.LookPath(args[0]); err == nil {
			cmd := exec.CommandContext(ctx, args[0], args[1:]...)
			cmd.WaitDelay = time.Second
			return cmd, nil
		}
	}
	return nil, errors.New("install wl-clipboard, xclip or xsel for manual clipboard access")
}

func readClip() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd, err := clipboardCmd(ctx, false)
	if err != nil {
		return "", err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", err
	}
	b, readErr := io.ReadAll(io.LimitReader(out, 65537))
	out.Close()
	err = cmd.Wait()
	if len(b) > 65536 {
		return "", errors.New("clipboard exceeds 64 KiB")
	}
	if readErr != nil {
		return "", readErr
	}
	return string(b), err
}

func writeClip(value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd, err := clipboardCmd(ctx, true)
	if err != nil {
		return err
	}
	cmd.Stdin = strings.NewReader(value)
	return cmd.Run()
}

func markDownload(string) error { return nil }
func clipImageJob(string) (job, error) {
	return job{}, errors.New("use the desktop app to send an image from the clipboard")
}
