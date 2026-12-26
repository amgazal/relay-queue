package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/amgazal/relay-queue/internal/application"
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

// Without a limit, a claim that hasn't committed must not hold up the rest of
// the application. A policy change still has to wait for it.
func TestUnlimitedClaimsDoNotTakeTurns(t *testing.T) {
	q := database(t)
	ctx := t.Context()
	first := submit(t, q, Submission{Kind: "task", Payload: []byte("{}")})
	for range 3 {
		submit(t, q, Submission{Kind: "task", Payload: []byte("{}")})
	}
	tx, err := q.pool.Begin(ctx)
	check(t, err)
	defer tx.Rollback(context.Background())
	_, err = tx.Exec(ctx, `UPDATE jobs SET state='running',attempt_count=1,lease_owner='slow',lock_token=gen_random_uuid(),
 lease_expires_at=now()+interval '1 minute' WHERE id=$1`, first.ID)
	check(t, err)

	soon, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	others, err := q.Claim(soon, "worker", 2, time.Minute)
	check(t, err)
	if len(others) != 2 {
		t.Fatalf("claimed %d beside an open claim, want 2", len(others))
	}
	_, err = q.Enqueue(soon, Submission{Kind: "task", Payload: []byte("{}")})
	check(t, err)

	brief, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop()
	if _, err = q.pool.Exec(brief, "UPDATE applications SET max_concurrent=1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a limit was applied during an open claim: %v", err)
	}
	check(t, tx.Commit(ctx))
	exec(t, q, "UPDATE applications SET max_concurrent=3")
	held, err := q.Claim(ctx, "worker", 5, time.Minute)
	check(t, err)
	if len(held) != 0 {
		t.Fatalf("claimed %d past the new limit", len(held))
	}
}

// Limits set while claims are running must hold from then on.
func TestLimitArrivesDuringClaims(t *testing.T) {
	q := database(t)
	ctx := t.Context()
	for range 200 {
		submit(t, q, Submission{Kind: "task", Payload: []byte("{}")})
	}
	var atChange int
	check(t, parallel(9, func(i int) error {
		if i == 8 {
			time.Sleep(10 * time.Millisecond)
			tx, err := q.pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err = tx.Exec(ctx, "UPDATE applications SET max_concurrent=5"); err != nil {
				return err
			}
			if err = tx.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE state='running'").Scan(&atChange); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		for range 20 {
			if _, err := q.Claim(ctx, "worker", 1, time.Minute); err != nil {
				return err
			}
		}
		return nil
	}))
	var running int
	check(t, q.pool.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE state='running'").Scan(&running))
	if running > max(atChange, 5) {
		t.Fatalf("%d were running when the limit arrived, then %d", atChange, running)
	}
}
