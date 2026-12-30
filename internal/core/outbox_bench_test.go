package core

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// Both cases use the public read/claim path against a real, unchanged
// index. No transfer or retry timer should be started for future jobs.
func BenchmarkOutboxIndex(b *testing.B) {
	a, _ := pair(b, 0, -1)
	for _, count := range []int{1, 256} {
		q, err := a.OpenOutbox(filepath.Join(b.TempDir(), "queue"), 1<<30)
		if err != nil {
			b.Fatal(err)
		}
		s, err := q.read()
		if err != nil {
			b.Fatal(err)
		}
		due := time.Now().UTC().Add(time.Hour)
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("%032x", i)
			key := fmt.Sprintf("%064x", i)
			s.Jobs = append(s.Jobs, Job{ID: id, Peer: "peer", Pin: key, SHA256: key, State: "pending", Due: due, Priority: i % 4})
			s.Admissions = append(s.Admissions, admission{ID: id, Key: key, Selection: key})
		}
		if err := q.save(s); err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("List%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if jobs, err := q.Jobs(); err != nil || len(jobs) != count {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("NotDue%d", count), func(b *testing.B) {
			ctx := context.Background()
			b.ReportAllocs()
			for b.Loop() {
				if j, err := q.RunJob(ctx, s.Jobs[count-1].ID); err != nil || j.ID != "" {
					b.Fatal(err)
				}
			}
		})
	}
}
