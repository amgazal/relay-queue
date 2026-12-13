package queue

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestDependencyLifecycle(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	task := Submission{Kind: "demo.noop", Payload: []byte("{}")}
	parent := submit(t, q, task)
	task.Predecessor = &parent.ID
	task.Priority = 100
	child := submit(t, q, task)
	other := submit(t, q, task)
	task.Predecessor = &child.ID
	grand := submit(t, q, task)
	empty := func() {
		t.Helper()
		got, err := q.Claim(ctx, "w", 12, time.Minute)
		check(t, err)
		if len(got) != 0 {
			t.Fatal("early claim", got)
		}
	}
	c := claim(t, q)
	if c.Job.ID != parent.ID {
		t.Fatal("order")
	}
	empty()
	check(t, q.FailPermanent(ctx, c.Ownership, "stop"))
	empty()
	_, err := q.Retry(ctx, parent.ID, 0)
	check(t, err)
	c = claim(t, q)
	check(t, parallel(2, func(i int) error {
		if i == 0 {
			return q.Complete(ctx, c.Ownership)
		}
		_, err := q.Cancel(ctx, other.ID)
		return err
	}))
	next := claim(t, q)
	if next.Job.ID != child.ID {
		t.Fatal("wrong child")
	}
	empty()
	check(t, q.Complete(ctx, next.Ownership))
	if claim(t, q).Job.ID != grand.ID {
		t.Fatal("stranded")
	}
	if _, err = q.pool.Exec(ctx, "UPDATE jobs SET predecessor_id=$1 WHERE id=$2", grand.ID, parent.ID); err == nil {
		t.Fatal("rewired")
	}
	if _, err = q.pool.Exec(ctx, "INSERT INTO jobs(id,kind,payload,predecessor_id) SELECT u,'self','{}',u FROM (SELECT gen_random_uuid() u) x"); err == nil {
		t.Fatal("self link")
	}
}

func TestDependencyFanout(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	task := Submission{Kind: "x", Payload: []byte("{}")}
	root := submit(t, q, task)
	c := claim(t, q)
	task.Predecessor = &root.ID
	check(t, parallel(33, func(i int) error {
		if i == 0 {
			return q.Complete(ctx, c.Ownership)
		}
		_, err := q.Enqueue(ctx, task)
		return err
	}))
	check(t, parallel(8, func(i int) error {
		for {
			batch, err := q.Claim(ctx, fmt.Sprint(i), 1, time.Minute)
			if err != nil || len(batch) == 0 {
				return err
			}
			if err = q.Complete(ctx, batch[0].Ownership); err != nil {
				return err
			}
		}
	}))
	var n int
	check(t, q.pool.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE state='succeeded' AND attempt_count=1").Scan(&n))
	if n != 33 {
		t.Fatal(n)
	}
	_, _, err := q.Submit(ctx, task, 60, 1)
	check(t, err)
	_, _, err = q.Submit(ctx, task, 0, 1)
	if !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
}

func TestDependencyDepthAndPolicy(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	task := Submission{Kind: "x", Payload: []byte("{}")}
	parent := submit(t, q, task)
	for range 64 {
		prior := parent.ID
		task.Predecessor = &prior
		parent = submit(t, q, task)
	}
	task.Predecessor = &parent.ID
	if _, err := q.Enqueue(ctx, task); err == nil {
		t.Fatal("accepted link 65")
	}
	root := claim(t, q)
	task.Predecessor = &root.Job.ID
	task.Priority = 10
	sibling := submit(t, q, task)
	// No dependent may consume a slot while waiting. Lower the cap before release.
	exec(t, q, "UPDATE applications SET max_concurrent=1")
	check(t, q.Complete(ctx, root.Ownership))
	batch, err := q.Claim(ctx, "one", 16, time.Minute)
	check(t, err)
	if len(batch) != 1 {
		t.Fatal("cap after release", len(batch))
	}
	extra, err := q.Claim(ctx, "two", 1, time.Minute)
	check(t, err)
	if len(extra) != 0 {
		t.Fatal("cross-worker bypass")
	}
	check(t, q.Complete(ctx, batch[0].Ownership))
	if batch[0].Job.ID != sibling.ID || claim(t, q).Job.ID == sibling.ID {
		t.Fatal("wrong claims")
	}
}

func TestDependencyAlreadyCompletedAndDelay(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	parent := submit(t, q, Submission{Kind: "x", Payload: []byte("{}")})
	check(t, q.Complete(ctx, claim(t, q).Ownership))
	task := Submission{Kind: "y", Payload: []byte("{}"), Predecessor: &parent.ID}
	child, _, err := q.Submit(ctx, task, 120, 0)
	check(t, err)
	batch, err := q.Claim(ctx, "one", 1, time.Minute)
	check(t, err)
	if len(batch) != 0 {
		t.Fatal("delay bypass")
	}
	exec(t, q, "UPDATE jobs SET available_at=now() WHERE id=$1", child.ID)
	if claim(t, q).Job.ID != child.ID {
		t.Fatal("not eligible")
	}
}
