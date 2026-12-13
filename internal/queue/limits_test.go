package queue

import (
	"github.com/amgazal/relay-queue/internal/application"
	"testing"
	"time"
)

func TestGlobalPolicy(t *testing.T) {
	q := database(t)
	ctx := t.Context()
	exec(t, q, "UPDATE applications SET max_concurrent=3")
	for range 40 {
		submit(t, q, Submission{Kind: "task", Payload: []byte("{}")})
	}
	var small string
	check(t, q.pool.QueryRow(ctx, "INSERT INTO applications(name) VALUES('small') RETURNING id::text").Scan(&small))
	batches := make([][]Claim, 24)
	check(t, parallel(len(batches), func(i int) error {
		var err error
		batches[i], err = q.Claim(ctx, "worker", 4, time.Minute)
		return err
	}))
	var running []Claim
	for _, b := range batches {
		running = append(running, b...)
	}
	if len(running) != 3 {
		t.Fatalf("expected three, got %d", len(running))
	}
	exec(t, q, "UPDATE applications SET max_concurrent=1")
	_, err := q.Enqueue(application.WithID(ctx, small), Submission{Kind: "other", Payload: []byte("{}")})
	check(t, err)
	other := claim(t, q)
	if other.Job.ApplicationID != small {
		t.Fatal("blocked eligible application")
	}
	for _, c := range running {
		batch, err := q.Claim(ctx, "other", 5, time.Minute)
		check(t, err)
		if len(batch) != 0 {
			t.Fatal("oversubscribed after reduction")
		}
		check(t, q.Complete(ctx, c.Ownership))
	}
	abandoned := claim(t, q)
	exec(t, q, "UPDATE jobs SET lease_expires_at=now()-interval '1 second' WHERE id=$1", abandoned.Job.ID)
	n, err := q.ReapExpired(ctx, 10)
	check(t, err)
	if n != 1 {
		t.Fatal(n)
	}
	claim(t, q)
	if err := q.Complete(ctx, abandoned.Ownership); err != ErrLeaseLost {
		t.Fatal(err)
	}
}
