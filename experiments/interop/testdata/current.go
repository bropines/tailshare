package main

import (
	ts "github.com/bropines/tailshare"
	"sync/atomic"
)

func configure(cfg *ts.Config, mode string) {
	cfg.AdaptiveBlocks = mode == "adaptive" || mode == "adaptive-eco"
	cfg.LowPower = mode == "eco" || mode == "adaptive-eco"
}

var observed atomic.Int64

func track(ev ts.Event) {
	if ev.Type == "progress" && ev.BlockBytes != 0 {
		observed.Store(ev.BlockBytes)
	}
}
func blockSize() int64 { return observed.Load() }
