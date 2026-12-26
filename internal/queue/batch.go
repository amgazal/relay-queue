package queue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/amgazal/relay-queue/internal/application"
	"github.com/jackc/pgx/v5"
)

// MaxBatch is the most jobs one batch can hold.
const MaxBatch = 500

type BatchItem struct {
	Submission
	Delay int32
}

type BatchResult struct {
	Job     Job
	Created bool
}

// SubmitBatch stores every job in one transaction, so either all of them are
// kept or none are. Results are in the order the jobs were given. A repeated
// key returns the job it already names, as it does for a single submission.
func (q *Queue) SubmitBatch(ctx context.Context, items []BatchItem, limit int) ([]BatchResult, error) {
	if len(items) == 0 || len(items) > MaxBatch || limit < 0 {
		return nil, ErrInvalid
	}
	began := time.Now()
	defer func() { q.Metrics.TransactionTime.Observe(time.Since(began).Seconds()) }()

	owner := application.ID(ctx)
	args := make([][]any, len(items))
	order := make([]int, len(items))
	for i := range items {
		if items[i].Predecessor != nil {
			return nil, ErrInvalid // Links belong in a workflow, which checks the whole graph.
		}
		var err error
		if args[i], err = items[i].arguments(owner, items[i].Delay); err != nil {
			return nil, err
		}
		order[i] = i
	}
	// Two batches holding the same keys in a different order could each wait for
	// the other. Inserting by key means one of them simply goes first.
	key := func(i int) string {
		if items[i].IdempotencyKey == nil {
			return ""
		}
		return *items[i].IdempotencyKey
	}
	slices.SortStableFunc(order, func(a, b int) int { return strings.Compare(key(a), key(b)) })

	var results []BatchResult
	created := 0
	err := pgx.BeginTxFunc(ctx, q.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		results, created = make([]BatchResult, len(items)), 0
		if err := admissionLock(ctx, tx, limit); err != nil {
			return err
		}
		batch := &pgx.Batch{}
		for _, i := range order {
			batch.Queue(insertJob, args[i]...).QueryRow(func(row pgx.Row) error {
				err := row.Scan(results[i].Job.columns()...)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil // The key is taken. Compared below, once the pipeline is free.
				}
				if err == nil {
					results[i].Created = true
					created++
				}
				return err
			})
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		if created < len(items) {
			for i := range results {
				if results[i].Created {
					continue
				}
				var err error
				if results[i].Job, err = replay(ctx, tx, args[i]); err != nil {
					return err
				}
			}
		}
		if created == 0 {
			return nil
		}
		if err := checkCapacity(ctx, tx, limit); err != nil {
			return err
		}
		return q.admit(ctx, tx, owner, items, results)
	})
	if errors.Is(err, ErrConflict) {
		q.Metrics.Conflicts.Inc()
	}
	if err != nil {
		return nil, err
	}
	q.Metrics.Submitted.Add(float64(created))
	return results, nil
}

// admit applies the application's own rules to the jobs a batch created.
func (q *Queue) admit(ctx context.Context, tx pgx.Tx, owner string, items []BatchItem, results []BatchResult) error {
	var top int32
	var queues []string
	first := true
	for i, r := range results {
		if !r.Created {
			continue
		}
		if first || items[i].Priority > top {
			top = items[i].Priority
		}
		first = false
		if !slices.Contains(queues, r.Job.Queue) {
			queues = append(queues, r.Job.Queue)
		}
	}
	budget, permitted, err := lockPolicy(ctx, tx, owner, top, queues)
	if err != nil {
		return err
	}
	if !permitted {
		return ErrPolicy
	}
	return checkBudget(ctx, tx, owner, budget)
}
