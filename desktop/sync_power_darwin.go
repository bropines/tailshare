package main

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

func init() {
	externalPower = func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "batt").Output()
		return err == nil && strings.Contains(strings.SplitN(string(b), "\n", 2)[0], "'AC Power'")
	}
}
