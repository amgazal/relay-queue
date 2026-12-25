package queue

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/amgazal/relay-queue/internal/application"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// MaxResult bounds a stored result. Larger output belongs in the caller's storage.
const MaxResult = 64 << 10

// RemoteClaim claims for a worker outside this process. It only ever returns
// the calling application's jobs, and only the types that worker asked for.
func (q *Queue) RemoteClaim(ctx context.Context, worker string, routes, kinds []string, limit int, lease time.Duration) ([]Claim, error) {
	if len(routes) == 0 || len(kinds) == 0 {
		return nil, ErrInvalid
	}
	scoped := &Queue{pool: q.pool, Metrics: q.Metrics, Routes: routes, Kinds: kinds, owner: application.ID(ctx)}
	return scoped.Claim(ctx, worker, limit, lease)
}

// Remote recovers the ownership behind a lease token. Every later step checks
// the token again under a row lock, so a stale answer here cannot do harm.
func (q *Queue) Remote(ctx context.Context, job, token string) (Ownership, error) {
	var id pgtype.UUID
	if id.Scan(job) != nil || id.Scan(token) != nil {
		return Ownership{}, ErrLeaseLost
	}
	o := Ownership{JobID: job, Token: token}
	err := q.pool.QueryRow(ctx, "SELECT lease_owner FROM jobs WHERE id=$1 AND application_id=$2 AND lock_token=$3 AND state='running'", job, application.ID(ctx), token).Scan(&o.Worker)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrLeaseLost
	}
	return o, err
}

// CompleteWith finishes a job and stores what its handler returned.
func (q *Queue) CompleteWith(ctx context.Context, o Ownership, result json.RawMessage) error {
	if len(result) > MaxResult || !json.Valid(result) {
		return ErrInvalid
	}
	err := q.owned(ctx, o, func(tx pgx.Tx, n, _ int32) error {
		if err := finish(ctx, tx, o, n, false, "succeeded", nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE jobs SET result=$2 WHERE id=$1", o.JobID, result)
		return err
	})
	if err == nil {
		q.Metrics.Completed.Inc()
	}
	return err
}

// Hub shares one PostgreSQL notification connection between every waiting request.
type Hub struct {
	mu   sync.Mutex
	next chan struct{}
}

func NewHub() *Hub { return &Hub{next: make(chan struct{})} }

// Next returns a channel that closes when any route may have new work.
func (h *Hub) Next() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.next
}
func (h *Hub) wake() {
	h.mu.Lock()
	defer h.mu.Unlock()
	close(h.next)
	h.next = make(chan struct{})
}

// Run listens until ctx ends and reconnects after a failure. Waiting requests
// also look on their own every second, so a lost connection only adds delay.
func (h *Hub) Run(ctx context.Context, q *Queue) {
	for ctx.Err() == nil {
		_ = q.listen(ctx, func(string) bool { h.wake(); return true })
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
