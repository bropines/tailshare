package core

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestOutboxConcurrentOperation(t *testing.T) {
	a, b := pair(t, 0, -1)
	q := openTestQueue(t, a)
	source, err := os.CreateTemp(t.TempDir(), "source")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if _, err = source.WriteString("example"); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	open := func(ctx context.Context, _, _ string) (*os.File, string, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-release:
		}
		file, err := os.Open(source.Name())
		return file, "example.txt", err
	}
	enqueue := func() (Job, bool, error) {
		return q.EnqueueSelection(ctx, strings.Repeat("a", 64), strings.Repeat("b", 32), "peer", "picker", open)
	}
	result := make(chan error, 1)
	go func() { _, _, err := enqueue(); result <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, _, err := enqueue(); err != ErrBusy {
		t.Fatal(err)
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	j, replay, err := enqueue()
	if err != nil || !replay || j.Size != 7 || j.ID == "" {
		t.Fatal(j, replay, err)
	}
	go func() { _, err := q.RunNext(ctx); result <- err }()
	if err := b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if again, replay, err := enqueue(); err != nil || !replay || again != j {
		t.Fatal(again, replay, err)
	}
	if jobs, err := q.Jobs(); err != nil || len(jobs) != 0 {
		t.Fatal(jobs, err)
	}
}

func TestOutboxRetention(t *testing.T) {
	var s queueState
	for i := 0; i <= retainedAdmissions+1; i++ {
		id := fmt.Sprintf("%032x", i)
		key := fmt.Sprintf("%064x", i)
		s.Admissions = append(s.Admissions, admission{ID: id, Key: key, Selection: key})
		if i == 0 {
			s.Jobs = append(s.Jobs, Job{ID: id})
		} else {
			s.retireAdmission(id)
		}
	}
	if !validAdmissions(s.Admissions, s.Jobs) || len(s.Admissions) != retainedAdmissions+1 || s.Admissions[0].ID != s.Jobs[0].ID || s.Admissions[1].ID != fmt.Sprintf("%032x", 2) {
		t.Fatal("wrong retirement order")
	}
	s.Admissions[2] = s.Admissions[1]
	if validAdmissions(s.Admissions, s.Jobs) {
		t.Fatal("accepted duplicate")
	}
}
