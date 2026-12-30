package main

import (
	"context"
	"errors"
	"flag"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type syncConditions struct {
	ac      bool
	network string
}

func (c *syncConditions) flags(f *flag.FlagSet) {
	f.BoolVar(&c.ac, "ac", false, "require external power")
	f.StringVar(&c.network, "network", "", "require active approved network profile UUID")
}

var externalPower = func() bool { return false }

func activeProfile(ctx context.Context, id string) bool {
	if !requestID.MatchString(id) {
		return false
	}
	if runtime.GOOS == "windows" {
		for _, current := range trustedCandidates() {
			if strings.EqualFold(strings.Trim(current, "{}"), id) {
				return true
			}
		}
	}
	if runtime.GOOS == "linux" {
		out, err := exec.CommandContext(ctx, "/usr/bin/nmcli", "-t", "-f", "UUID,TYPE", "connection", "show", "--active").Output()
		if err != nil {
			return false
		}
		for _, line := range strings.Split(string(out), "\n") {
			key, kind, _ := strings.Cut(line, ":")
			if strings.EqualFold(key, id) && (kind == "802-11-wireless" || kind == "802-3-ethernet" || kind == "wifi" || kind == "ethernet") {
				return true
			}
		}
	}
	return false
}
func (c syncConditions) watch(parent context.Context) (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(parent)
	if !c.ac && c.network == "" {
		return ctx, cancel, nil
	}
	ok := func() bool {
		probe, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		return (!c.ac || externalPower()) && (c.network == "" || activeProfile(probe, c.network))
	}
	if !ok() {
		cancel()
		return nil, nil, errors.New("sync conditions unavailable or not met")
	}
	go func() {
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !ok() {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel, nil
}
