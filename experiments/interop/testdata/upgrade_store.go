package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	ts "github.com/bropines/tailshare"
)

func configureUpgrade(a, b *ts.Config, version, mode, dir string) {
	a.DisableFastFiles = version == "v0.3.6"
	if version == "v2-eco" || (version == "v2-coarse" && mode == "pause") {
		a.AdaptiveBlocks = true
		a.LowPower = mode == "pause"
		b.AdaptiveBlocks = true
		b.LowPower = mode == "pause"
	}
	if mode != "pause" && mode != "resume" {
		b.ReceiptDir = filepath.Join(dir, "receipts")
	}
	if mode == "resume" {
		old, err := ts.ListPartials(b.ReceiveDir)
		check(err)
		a.Event = func(ev ts.Event) {
			if ev.Type == "progress" && ev.BlockBytes != 0 {
				unit.Store(ev.BlockBytes)
			}
		}
		if version == "v2-eco" || version == "v2-coarse" || version == "v2" {
			expect(len(old) == 1 && old[0].Done >= 4<<20, "no old partial ", old)
		} else {
			expect(len(old) == 0, "legacy partial misclassified ", old)
		}
	}
}

func queue(ctx context.Context, a *ts.Engine, mode, dir string, deliver func(string, func() error)) {
	path := filepath.Join(dir, "queue")
	read := func() []byte {
		b, err := os.ReadFile(filepath.Join(path, "queue.json"))
		check(err)
		return b
	}
	var legacy []byte
	if mode != "crash" {
		legacy = read()
	}
	q, err := a.OpenOutbox(path, 32<<20)
	check(err)
	if mode == "crash" {
		f, err := os.Open(filepath.Join(dir, "source"))
		check(err)
		defer f.Close()
		job, err := q.Enqueue(ctx, "fixture", f, "first.bin", time.Time{}, 1)
		check(err)
		_, err = q.Enqueue(ctx, "fixture", f, "next.bin", time.Time{}, 0)
		check(err)
		deliver(job.Name, func() error { _, err := q.RunJob(ctx, job.ID); return err })
		panic("receiver did not interrupt the ACK")
	}
	jobs, err := q.Jobs()
	check(err)
	expect(len(jobs) == 2 && bytes.Equal(legacy, read()), "upgrade mutated index on open")
	var first, next ts.Job
	for _, job := range jobs {
		if job.Name == "first.bin" {
			first = job
		}
		if job.Name == "next.bin" {
			next = job
		}
	}
	expect(first.State == "uncertain" && first.Operation != "" && first.Attempts == 1 && next.State == "pending" && next.Attempts == 0, "bad restored jobs ", jobs)
	empty, err := q.RunJob(ctx, first.ID)
	check(err)
	expect(empty.ID == "", "uncertain job scheduled again")
	found, err := q.Reconcile(ctx, first.ID)
	check(err)
	if mode == "missing" {
		expect(!found && bytes.Equal(legacy, read()), "missing receipt changed disposition")
		return
	}
	expect(mode == "recover" && found, "durable receipt lost")
	var state struct{ Version int }
	check(json.Unmarshal(read(), &state))
	expect(state.Version == 1, "missing index migration")
	jobs, err = q.Jobs()
	check(err)
	expect(len(jobs) == 1 && jobs[0] == next, "pending job changed ", jobs)
	deliver(next.Name, func() error {
		done, err := q.RunNext(ctx)
		if err == nil {
			expect(done.State == "delivered" && done.ID == next.ID, "bad final state ", done)
		}
		return err
	})
	jobs, err = q.Jobs()
	check(err)
	expect(len(jobs) == 0, "jobs remain")
}
