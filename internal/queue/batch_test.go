package queue

import (
	"errors"
	"fmt"
	"testing"

	"github.com/amgazal/relay-queue/internal/application"
)

func named(kind, key string) BatchItem {
	return BatchItem{Submission: Submission{Kind: kind, Payload: []byte("{}"), IdempotencyKey: &key}}
}

func count(t *testing.T, q *Queue) (n int) {
	t.Helper()
	check(t, q.pool.QueryRow(t.Context(), "SELECT count(*) FROM jobs").Scan(&n))
	return n
}

func TestBatchKeepsOrderAndReplays(t *testing.T) {
	q := database(t)
	items := []BatchItem{named("c", "3"), {Submission: Submission{Kind: "plain", Payload: []byte("1")}}, named("a", "1"), named("b", "2")}
	first, err := q.SubmitBatch(t.Context(), items, 0)
	check(t, err)
	for i, r := range first {
		if !r.Created || r.Job.Kind != items[i].Kind || r.Job.ID == "" {
			t.Fatalf("job %d: %+v", i, r)
		}
	}
	// A client that never saw the answer sends the same thing again, plus one more.
	again, err := q.SubmitBatch(t.Context(), append([]BatchItem{named("d", "4")}, items[2:]...), 0)
	check(t, err)
	if !again[0].Created || again[1].Created || again[1].Job.ID != first[2].Job.ID || again[2].Job.ID != first[3].Job.ID {
		t.Fatalf("replay: %+v", again)
	}
	// The same key twice in one batch is one job.
	twice, err := q.SubmitBatch(t.Context(), []BatchItem{named("e", "5"), named("e", "5")}, 0)
	check(t, err)
	if !twice[0].Created || twice[1].Created || twice[0].Job.ID != twice[1].Job.ID {
		t.Fatalf("repeated key: %+v", twice)
	}
	if n := count(t, q); n != 6 {
		t.Fatalf("stored %d jobs, want 6", n)
	}
}

func TestBatchIsAllOrNothing(t *testing.T) {
	q := database(t)
	_, err := q.Enqueue(t.Context(), named("a", "taken").Submission)
	check(t, err)
	for name, test := range map[string]struct {
		items []BatchItem
		limit int
		want  error
	}{
		"a key that names a different job": {[]BatchItem{named("a", "new"), named("other", "taken")}, 0, ErrConflict},
		"one invalid job":                  {[]BatchItem{named("a", "new"), named("", "blank")}, 0, ErrInvalid},
		"more than the queue may hold":     {[]BatchItem{named("a", "new"), named("a", "newer")}, 2, ErrCapacity},
		"nothing":                          {nil, 0, ErrInvalid},
		"too many":                         {make([]BatchItem, MaxBatch+1), 0, ErrInvalid},
	} {
		if _, err := q.SubmitBatch(t.Context(), test.items, test.limit); !errors.Is(err, test.want) {
			t.Fatalf("%s: got %v, want %v", name, err, test.want)
		}
	}
	exec(t, q, "UPDATE applications SET submissions_per_minute=2 WHERE id=$1", application.Legacy)
	if _, err := q.SubmitBatch(t.Context(), []BatchItem{named("a", "x"), named("a", "y")}, 0); !errors.Is(err, ErrCapacity) {
		t.Fatalf("budget: %v", err)
	}
	exec(t, q, "UPDATE applications SET submissions_per_minute=0,max_priority=1 WHERE id=$1", application.Legacy)
	high := named("a", "high")
	high.Priority = 2
	if _, err := q.SubmitBatch(t.Context(), []BatchItem{named("a", "x"), high}, 0); !errors.Is(err, ErrPolicy) {
		t.Fatalf("policy: %v", err)
	}
	if n := count(t, q); n != 1 {
		t.Fatalf("refused batches left %d jobs", n-1)
	}
}

// Clients that retry overlapping batches in a different order must not deadlock.
func TestOverlappingBatches(t *testing.T) {
	q := database(t)
	const jobs = 60
	check(t, parallel(8, func(worker int) error {
		items := make([]BatchItem, jobs)
		for i := range items {
			at := i
			if worker%2 == 1 {
				at = jobs - 1 - i
			}
			items[at] = named("a", fmt.Sprintf("k%02d", i))
		}
		_, err := q.SubmitBatch(t.Context(), items, 0)
		return err
	}))
	if n := count(t, q); n != jobs {
		t.Fatalf("stored %d jobs, want %d", n, jobs)
	}
}
