package main

import (
	"context"
	ts "github.com/bropines/tailshare"
	"time"
)

func publish(ctx context.Context, e *ts.Engine, pin string, items []ts.Item) {
	must(e.PublishDriveWithTimes(ctx, "fixture", pin, items, time.Minute))
}
func list(ctx context.Context, e *ts.Engine) (ts.DriveEntry, bool) {
	rows, err := e.ListDriveWithTimes(ctx, "fixture")
	must(err)
	if len(rows) != 1 {
		panic("expected one file")
	}
	return rows[0].DriveEntry, rows[0].ModifiedMS != nil
}
