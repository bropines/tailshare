package main

import (
	"context"
	ts "github.com/bropines/tailshare"
)

func configureUpgrade(_, _ *ts.Config, _, _, _ string) {}
func queue(context.Context, *ts.Engine, string, string, func(string, func() error)) {
	panic("outbox unavailable in release tags")
}
