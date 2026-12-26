// Package queue implements durable job transitions in PostgreSQL.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/amgazal/relay-queue/internal/application"
	"github.com/amgazal/relay-queue/internal/metrics"
	"math"
	"math/rand/v2"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrInvalid   Error = "invalid queue input"
	ErrConflict  Error = "conflicting idempotency key"
	ErrLeaseLost Error = "claim is no longer valid"
)

var routePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

func ValidRoute(name string) bool { return routePattern.MatchString(name) }

type Queue struct {
	pool    *pgxpool.Pool
	Metrics *metrics.Metrics
	Routes  []string
	// Kinds limits claims to types this worker can run. Nil claims any type.
	Kinds []string
	owner string // set only for remote claims
}

func New(pool *pgxpool.Pool) *Queue { return WithMetrics(pool, metrics.New(nil)) }

func WithMetrics(pool *pgxpool.Pool, m *metrics.Metrics) *Queue {
	return &Queue{pool: pool, Metrics: m}
}

type Submission struct {
	Predecessor            *string
	RetryInitial, RetryMax int32
	Queue                  string
	Kind                   string
	Payload                json.RawMessage
	Priority               int32
	ScheduledAt            *time.Time
	MaxAttempts            int32 // Zero selects five attempts.
	IdempotencyKey         *string
}

type Job struct {
	ApplicationID, Queue                string
	ID, Kind, State                     string
	Payload                             json.RawMessage
	Priority, AttemptCount, MaxAttempts int32
	AvailableAt                         time.Time
}

type Ownership struct{ JobID, Worker, Token string }
type Claim struct {
	Job            Job
	Ownership      Ownership
	LeaseExpiresAt time.Time
}

const fields = "j.id::text,j.kind,j.state,j.payload,j.priority,j.attempt_count,j.max_attempts,j.available_at,j.application_id::text,j.queue_name"

func (j *Job) columns() []any {
	return []any{&j.ID, &j.Kind, &j.State, &j.Payload, &j.Priority, &j.AttemptCount, &j.MaxAttempts, &j.AvailableAt, &j.ApplicationID, &j.Queue}
}

func (q *Queue) Enqueue(ctx context.Context, s Submission) (Job, error) {
	j, _, err := q.Submit(ctx, s, 0, 0)
	return j, err
}

var ErrPolicy = errors.New("application execution policy denied")

// Submit adds relative scheduling and optional active-job admission control.
func (q *Queue) Submit(ctx context.Context, s Submission, delay int32, limit int) (Job, bool, error) {
	var j Job
	var created bool
	began := time.Now()
	defer func() { q.Metrics.TransactionTime.Observe(time.Since(began).Seconds()) }()
	err := pgx.BeginTxFunc(ctx, q.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q.Metrics.BeginTime.Observe(time.Since(began).Seconds())
		if s.Predecessor != nil {
			if err := application.BindActor(ctx, tx); err != nil {
				return err
			}
		}
		var err error
		wrote := time.Now()
		j, created, err = SubmitTx(ctx, tx, s, delay, limit)
		q.Metrics.InsertTime.Observe(time.Since(wrote).Seconds())
		if err != nil || !created {
			return err
		}
		// Serialize the admission decision across replicas. Replays have no cost.
		var budget int
		var permitted bool
		locking := time.Now()
		budget, permitted, err = lockPolicy(ctx, tx, application.ID(ctx), j.Priority, []string{j.Queue})
		q.Metrics.PolicyTime.Observe(time.Since(locking).Seconds())
		if err == nil && !permitted {
			return ErrPolicy
		}
		if err != nil {
			return err
		}
		return checkBudget(ctx, tx, application.ID(ctx), budget)
	})
	if errors.Is(err, ErrConflict) {
		q.Metrics.Conflicts.Inc()
	}
	if err != nil {
		return Job{}, false, err
	}
	if created {
		q.Metrics.Submitted.Inc()
	}
	return j, created, nil
}

// lockPolicy returns an application's submission budget and whether it may use
// this priority and these queues. A budget needs an exact count, so those
// submissions take turns. Without one they only share the row, which still
// orders them against a policy change. A budget that arrives between the two
// statements is applied, without the turn-taking, to the few already waiting.
func lockPolicy(ctx context.Context, tx pgx.Tx, owner string, priority int32, queues []string) (budget int, permitted bool, err error) {
	if err = tx.QueryRow(ctx, "SELECT submissions_per_minute FROM applications WHERE id=$1", owner).Scan(&budget); err != nil {
		return 0, false, err
	}
	lock := "FOR SHARE"
	if budget > 0 {
		lock = "FOR NO KEY UPDATE"
	}
	err = tx.QueryRow(ctx, "SELECT submissions_per_minute, $2<=max_priority AND (cardinality(allowed_queues)=0 OR $3::text[]<@allowed_queues) FROM applications WHERE id=$1 "+lock, owner, priority, queues).Scan(&budget, &permitted)
	return budget, permitted, err
}

// checkBudget counts the last minute's submissions. It starts after the
// application lock is held, and its stable cutoff lets the ownership/time index
// skip older jobs.
func checkBudget(ctx context.Context, tx pgx.Tx, owner string, budget int) error {
	if budget == 0 {
		return nil
	}
	var exceeded bool
	err := tx.QueryRow(ctx, "SELECT count(*)>$2 FROM jobs WHERE application_id=$1 AND created_at>=statement_timestamp()-interval '1 minute'", owner, budget).Scan(&exceeded)
	if err == nil && exceeded {
		return ErrCapacity
	}
	return err
}

const insertJob = `INSERT INTO jobs AS j(kind,payload,priority,requested_at,available_at,max_attempts,idempotency_key,delay_seconds,application_id,queue_name,retry_initial_seconds,retry_max_seconds,predecessor_id)
 VALUES($1,$2,$3,$4,coalesce($4,now()+$7::integer * interval '1 second'),$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT(application_id,idempotency_key) DO NOTHING RETURNING ` + fields

// arguments fills in defaults and returns the values insertJob expects.
func (s Submission) arguments(owner string, delay int32) ([]any, error) {
	if delay < 0 || (s.ScheduledAt != nil && delay != 0) ||
		strings.TrimSpace(s.Kind) == "" || !json.Valid(s.Payload) || s.MaxAttempts < 0 || (s.IdempotencyKey != nil && strings.TrimSpace(*s.IdempotencyKey) == "") {
		return nil, ErrInvalid
	}
	if s.RetryInitial == 0 {
		s.RetryInitial = 1
	}
	if s.RetryMax == 0 {
		s.RetryMax = 300
	}
	if s.RetryInitial < 1 || s.RetryMax < s.RetryInitial || s.RetryMax > 3600 {
		return nil, ErrInvalid
	}
	if s.MaxAttempts == 0 {
		s.MaxAttempts = 5
	}
	if s.Queue == "" {
		s.Queue = "default"
	}
	return []any{s.Kind, s.Payload, s.Priority, s.ScheduledAt, s.MaxAttempts, s.IdempotencyKey, delay, owner, s.Queue, s.RetryInitial, s.RetryMax, s.Predecessor}, nil
}

// replay finds the job a repeated key already names. A fresh READ COMMITTED
// snapshot sees the winning insert after a concurrent conflict.
func replay(ctx context.Context, tx pgx.Tx, args []any) (Job, error) {
	var j Job
	var same bool
	err := tx.QueryRow(ctx, `SELECT `+fields+`,kind=$1 AND payload=$2 AND priority=$3 AND requested_at IS NOT DISTINCT FROM $4 AND coalesce(original_max_attempts,max_attempts)=$5 AND delay_seconds=$7 AND queue_name=$9 AND retry_initial_seconds=$10 AND retry_max_seconds=$11 AND predecessor_id IS NOT DISTINCT FROM $12::uuid
 FROM jobs j WHERE idempotency_key=$6 AND application_id=$8`, args...).Scan(append(j.columns(), &same)...)
	if err == nil && !same {
		return Job{}, ErrConflict
	}
	return j, err
}

// SubmitTx submits within the caller's READ COMMITTED transaction. Roll back on error.
func SubmitTx(ctx context.Context, tx pgx.Tx, s Submission, delay int32, limit int) (Job, bool, error) {
	if limit < 0 {
		return Job{}, false, ErrInvalid
	}
	args, err := s.arguments(application.ID(ctx), delay)
	if err != nil {
		return Job{}, false, err
	}
	if err := admissionLock(ctx, tx, limit); err != nil {
		return Job{}, false, err
	}
	var j Job
	err = tx.QueryRow(ctx, insertJob, args...).Scan(j.columns()...)
	if err == nil {
		return j, true, checkCapacity(ctx, tx, limit)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, err
	}
	j, err = replay(ctx, tx, args)
	return j, false, err
}

func (q *Queue) Claim(ctx context.Context, worker string, limit int, lease time.Duration) ([]Claim, error) {
	start := time.Now()
	defer func() { q.Metrics.ClaimTime.Observe(time.Since(start).Seconds()) }()
	if strings.TrimSpace(worker) == "" || limit < 1 || lease.Microseconds() < 1 {
		return nil, ErrInvalid
	}
	// The history insert consumes the updated rows, so both writes succeed or roll back together.
	routes := q.Routes
	if routes == nil {
		routes = []string{"default"}
	}
	// Equality allows the queue-leading index to supply the requested order.
	// Only fixed SQL fragments are interpolated. Bind all route values.
	routeFilter, routeArg := "queue_name=ANY($4::text[])", any(routes)
	if len(routes) == 1 {
		routeFilter, routeArg = "queue_name=$4", routes[0]
	}
	args := []any{limit, worker, lease.Microseconds(), routeArg}
	if q.Kinds != nil {
		args = append(args, q.Kinds)
		routeFilter += fmt.Sprintf(" AND j.kind=ANY($%d::text[])", len(args))
	}
	if q.owner != "" {
		args = append(args, q.owner)
		routeFilter += fmt.Sprintf(" AND j.application_id=$%d", len(args))
	}
	// The indexes already hold jobs in this order. Statistics taken while the
	// queue is empty tell PostgreSQL to expect no backlog, and it would then sort
	// all of one to find each job. Turning sorts off adds a large nominal cost to
	// those a claim can't avoid, which would start the JIT compiler, so that goes
	// too. Both statements share one transaction and one round trip.
	batch := &pgx.Batch{}
	batch.Queue("SELECT set_config('enable_sort','off',true),set_config('jit','off',true)")
	batch.Queue(`WITH candidates AS (
 SELECT j.id FROM jobs j JOIN applications a ON a.id=j.application_id
 WHERE j.priority<=a.max_priority AND (cardinality(a.allowed_queues)=0 OR j.queue_name=ANY(a.allowed_queues))
 AND j.application_id NOT IN (SELECT r.application_id FROM jobs r JOIN applications p ON p.id=r.application_id
 WHERE r.state='running' AND p.max_concurrent>0 GROUP BY r.application_id,p.max_concurrent HAVING count(*)>=p.max_concurrent)
 AND (j.predecessor_id IS NULL OR (SELECT parent.state='succeeded' FROM jobs parent
       WHERE parent.id=j.predecessor_id AND parent.application_id=j.application_id))
 AND j.unmet=0 AND `+routeFilter+` AND state='queued' AND available_at<=statement_timestamp() AND attempt_count<max_attempts
 ORDER BY priority DESC,available_at,j.id LIMIT $1 FOR UPDATE OF j SKIP LOCKED
 ), claimed AS (
 UPDATE jobs j SET state='running',attempt_count=attempt_count+1,lease_owner=$2,lock_token=gen_random_uuid(),
 lease_expires_at=clock_timestamp()+$3::bigint * interval '1 microsecond', updated_at=clock_timestamp()
 FROM candidates c WHERE j.id=c.id RETURNING j.*
 ), history AS (
 INSERT INTO job_attempts(job_id,attempt_number,worker_id,lock_token,started_at)
 SELECT id,attempt_count,lease_owner,lock_token,clock_timestamp() FROM claimed RETURNING job_id
 ) SELECT `+fields+`,j.lock_token::text,j.lease_expires_at FROM claimed j JOIN history h ON h.job_id=j.id
 ORDER BY j.priority DESC,j.available_at,j.id`, args...)
	results := q.pool.SendBatch(ctx, batch)
	claims, err := collectClaims(results, worker)
	// Closing reports a failed commit. Without it the claim never happened.
	if closed := results.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return nil, err
	}
	return claims, nil
}

func collectClaims(results pgx.BatchResults, worker string) ([]Claim, error) {
	if _, err := results.Exec(); err != nil {
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Claim, error) {
		var c Claim
		err := row.Scan(append(c.Job.columns(), &c.Ownership.Token, &c.LeaseExpiresAt)...)
		c.Ownership.JobID, c.Ownership.Worker = c.Job.ID, worker
		return c, err
	})
}

// Lock first so a caller waiting behind another transaction checks the lease against fresh database time.
func (q *Queue) owned(ctx context.Context, o Ownership, fn func(pgx.Tx, int32, int32) error) error {
	var uuid pgtype.UUID
	if uuid.Scan(o.JobID) != nil || uuid.Scan(o.Token) != nil {
		return ErrLeaseLost
	}
	return pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		var n, max int32
		err := tx.QueryRow(ctx, `SELECT attempt_count,max_attempts FROM jobs WHERE id=$1 AND lease_owner=$2 AND lock_token=$3 AND state='running' FOR UPDATE`, o.JobID, o.Worker, o.Token).Scan(&n, &max)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		var live bool
		if err = tx.QueryRow(ctx, "SELECT lease_expires_at>clock_timestamp() FROM jobs WHERE id=$1", o.JobID).Scan(&live); err != nil {
			return err
		}
		if !live {
			return ErrLeaseLost
		}
		return fn(tx, n, max)
	})
}

func (q *Queue) Heartbeat(ctx context.Context, o Ownership, lease time.Duration) (time.Time, error) {
	if lease.Microseconds() < 1 {
		return time.Time{}, ErrInvalid
	}
	var deadline time.Time
	err := q.owned(ctx, o, func(tx pgx.Tx, _, _ int32) error {
		return tx.QueryRow(ctx, `UPDATE jobs SET lease_expires_at=greatest(lease_expires_at,clock_timestamp()+$2::bigint * interval '1 microsecond'),updated_at=clock_timestamp() WHERE id=$1 RETURNING lease_expires_at`, o.JobID, lease.Microseconds()).Scan(&deadline)
	})
	if err != nil {
		q.Metrics.RenewFailures.Inc()
	}
	return deadline, err
}

func (q *Queue) Complete(ctx context.Context, o Ownership) error {
	err := q.owned(ctx, o, func(tx pgx.Tx, n, max int32) error { return finish(ctx, tx, o, n, false, "succeeded", nil) })
	if err == nil {
		q.Metrics.Completed.Inc()
	}
	return err
}
func (q *Queue) Fail(ctx context.Context, o Ownership, message string) error {
	return q.fail(ctx, o, message, true)
}

func (q *Queue) FailPermanent(ctx context.Context, o Ownership, message string) error {
	return q.fail(ctx, o, message, false)
}

func (q *Queue) fail(ctx context.Context, o Ownership, message string, allowRetry bool) error {
	retry := false
	err := q.owned(ctx, o, func(tx pgx.Tx, n, max int32) error {
		retry = allowRetry && n < max
		return finish(ctx, tx, o, n, retry, "failed", &message)
	})
	if err == nil {
		q.Metrics.Failed.Inc()
		if retry {
			q.Metrics.Retries.WithLabelValues("failure").Inc()
		} else if allowRetry {
			q.Metrics.Exhausted.Inc()
		}
	}
	return err
}

// Equal jitter chooses between half and all of a capped exponential delay.
func retryDelay(n int32, sample float64) time.Duration {
	return backoff(n, 1, 300, sample)
}
func backoff(n, initial, maximum int32, sample float64) time.Duration {
	ceiling := time.Second * time.Duration(min(maximum, initial<<min(max(n-1, 0), 12)))
	return ceiling/2 + time.Duration(math.Floor(float64(ceiling/2)*sample))
}

func finish(ctx context.Context, tx pgx.Tx, o Ownership, n int32, retry bool, outcome string, message *string) error {
	tag, err := tx.Exec(ctx, `UPDATE job_attempts SET outcome=$4,error_message=$5,finished_at=clock_timestamp()
 WHERE job_id=$1 AND attempt_number=$2 AND lock_token=$3 AND outcome='running'`, o.JobID, n, o.Token, outcome, message)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("missing open attempt for job %s attempt %d", o.JobID, n)
	}
	state := "succeeded"
	var delay time.Duration
	if outcome != "succeeded" {
		state = "dead"
		if retry {
			state = "queued"
			var initial, maximum int32
			if err := tx.QueryRow(ctx, "SELECT retry_initial_seconds,retry_max_seconds FROM jobs WHERE id=$1", o.JobID).Scan(&initial, &maximum); err != nil {
				return err
			}
			delay = backoff(n, initial, maximum, rand.Float64())
		}
	}
	_, err = tx.Exec(ctx, `UPDATE jobs SET state=$2,lease_owner=NULL,lock_token=NULL,lease_expires_at=NULL,updated_at=clock_timestamp(),
 completed_at=CASE WHEN $2='succeeded' THEN clock_timestamp() END,
 available_at=CASE WHEN $2='queued' THEN clock_timestamp()+$3::bigint * interval '1 microsecond' ELSE available_at END WHERE id=$1`, o.JobID, state, delay.Microseconds())
	return err
}

func (q *Queue) ReapExpired(ctx context.Context, limit int) (int, error) {
	if limit < 1 {
		return 0, ErrInvalid
	}
	type expired struct {
		o      Ownership
		n, max int32
	}
	count, retries := 0, 0
	err := pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text,lease_owner,lock_token::text,attempt_count,max_attempts FROM jobs
 WHERE state='running' AND lease_expires_at<=statement_timestamp() ORDER BY lease_expires_at,id LIMIT $1 FOR UPDATE SKIP LOCKED`, limit)
		if err != nil {
			return err
		}
		batch, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expired, error) {
			var e expired
			err := row.Scan(&e.o.JobID, &e.o.Worker, &e.o.Token, &e.n, &e.max)
			return e, err
		})
		if err != nil {
			return err
		}
		for _, e := range batch {
			if e.n < e.max {
				retries++
			}
			if err := finish(ctx, tx, e.o, e.n, e.n < e.max, "expired", nil); err != nil {
				return err
			}
		}
		count = len(batch)
		return nil
	})
	if err != nil {
		return 0, err
	}
	q.Metrics.Recovered.Add(float64(count))
	q.Metrics.Exhausted.Add(float64(count - retries))
	if retries > 0 {
		q.Metrics.Retries.WithLabelValues("expired").Add(float64(retries))
	}
	return count, nil
}
