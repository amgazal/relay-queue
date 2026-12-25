package queue

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/amgazal/relay-queue/internal/application"
	"github.com/jackc/pgx/v5"
)

const (
	MaxWorkflowJobs  = 100
	MaxWorkflowEdges = 500

	ErrWorkflowMissing Error = "workflow not found"
)

// GraphError describes a workflow the caller can correct. Its text is safe to return.
type GraphError string

func (e GraphError) Error() string { return string(e) }

var nodeKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

type Node struct {
	Key   string
	After []string
	Delay int32
	Submission
}

type WorkflowSubmission struct {
	Name           string
	IdempotencyKey *string
	Nodes          []Node
}

// check rejects unknown references and cycles, and returns an order in which
// every job follows its prerequisites.
func (w WorkflowSubmission) check() ([]int, error) {
	if strings.TrimSpace(w.Name) == "" || len(w.Name) > 128 {
		return nil, GraphError("Give the workflow a name of 1 to 128 bytes.")
	}
	if len(w.Nodes) == 0 || len(w.Nodes) > MaxWorkflowJobs {
		return nil, GraphError(fmt.Sprintf("A workflow holds 1 to %d jobs.", MaxWorkflowJobs))
	}
	index := make(map[string]int, len(w.Nodes))
	for i, n := range w.Nodes {
		if !nodeKey.MatchString(n.Key) {
			return nil, GraphError("Job keys use 1 to 64 letters, digits, dots, dashes or underscores.")
		}
		if _, seen := index[n.Key]; seen {
			return nil, GraphError(fmt.Sprintf("Job key %q is used twice.", n.Key))
		}
		index[n.Key] = i
	}
	waiting := make([]int, len(w.Nodes))
	children := make([][]int, len(w.Nodes))
	edges := 0
	for i, n := range w.Nodes {
		seen := make(map[string]bool, len(n.After))
		for _, parent := range n.After {
			p, ok := index[parent]
			if !ok {
				return nil, GraphError(fmt.Sprintf("Job %q waits for %q, which is not in this workflow.", n.Key, truncate(parent)))
			}
			if seen[parent] {
				return nil, GraphError(fmt.Sprintf("Job %q lists %q twice.", n.Key, parent))
			}
			seen[parent] = true
			children[p] = append(children[p], i)
			waiting[i]++
			edges++
		}
	}
	if edges > MaxWorkflowEdges {
		return nil, GraphError(fmt.Sprintf("A workflow holds at most %d links.", MaxWorkflowEdges))
	}
	order := make([]int, 0, len(w.Nodes))
	for i, n := range waiting {
		if n == 0 {
			order = append(order, i)
		}
	}
	for at := 0; at < len(order); at++ {
		for _, child := range children[order[at]] {
			if waiting[child]--; waiting[child] == 0 {
				order = append(order, child)
			}
		}
	}
	if len(order) < len(w.Nodes) {
		var stuck []string
		for i, n := range waiting {
			if n > 0 && len(stuck) < 5 {
				stuck = append(stuck, w.Nodes[i].Key)
			}
		}
		return nil, GraphError("These jobs wait on each other in a loop: " + strings.Join(stuck, ", ") + ".")
	}
	return order, nil
}

func truncate(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

// SubmitWorkflow stores every job and link in one transaction, so a worker
// never sees part of a graph. Replaying the same key and body returns the original.
func (q *Queue) SubmitWorkflow(ctx context.Context, w WorkflowSubmission, limit int) (string, bool, error) {
	order, err := w.check()
	if err != nil {
		return "", false, err
	}
	canonical, err := json.Marshal(w)
	if err != nil {
		return "", false, ErrInvalid
	}
	digest := sha256.Sum256(canonical)
	var id string
	created := false
	err = pgx.BeginTxFunc(ctx, q.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := application.BindActor(ctx, tx); err != nil {
			return err
		}
		if err := admissionLock(ctx, tx, limit); err != nil {
			return err
		}
		owner := application.ID(ctx)
		err := tx.QueryRow(ctx, `INSERT INTO workflows(application_id,name,idempotency_key,request_digest) VALUES($1,$2,$3,$4)
 ON CONFLICT(application_id,idempotency_key) DO NOTHING RETURNING id::text`, owner, w.Name, w.IdempotencyKey, digest[:]).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			var prior []byte
			if err := tx.QueryRow(ctx, "SELECT id::text,request_digest FROM workflows WHERE application_id=$1 AND idempotency_key=$2", owner, w.IdempotencyKey).Scan(&id, &prior); err != nil {
				return err
			}
			if subtle.ConstantTimeCompare(prior, digest[:]) != 1 {
				return ErrConflict
			}
			return nil
		}
		if err != nil {
			return err
		}
		created = true
		batch := &pgx.Batch{}
		top := int32(-1 << 31)
		routes := map[string]bool{}
		for _, i := range order {
			n := w.Nodes[i]
			top = max(top, n.Priority)
			routes[n.Queue] = true
			batch.Queue(`INSERT INTO jobs(kind,payload,priority,available_at,max_attempts,delay_seconds,application_id,queue_name,retry_initial_seconds,retry_max_seconds,workflow_id,workflow_key,unmet)
 VALUES($1,$2,$3,now()+$4::integer*interval '1 second',$5,$4,$6,$7,$8,$9,$10,$11,$12)`,
				n.Kind, n.Payload, n.Priority, n.Delay, n.MaxAttempts, owner, n.Queue, n.RetryInitial, n.RetryMax, id, n.Key, len(n.After))
		}
		var parents, kids []string
		for _, n := range w.Nodes {
			for _, parent := range n.After {
				parents, kids = append(parents, parent), append(kids, n.Key)
			}
		}
		batch.Queue(`INSERT INTO workflow_edges(parent_id,child_id) SELECT p.id,c.id FROM unnest($2::text[],$3::text[]) AS link(parent,child)
 JOIN jobs p ON p.workflow_id=$1 AND p.workflow_key=link.parent JOIN jobs c ON c.workflow_id=$1 AND c.workflow_key=link.child`, id, parents, kids)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		names := make([]string, 0, len(routes))
		for route := range routes {
			names = append(names, route)
		}
		var budget int
		var permitted bool
		if err := tx.QueryRow(ctx, "SELECT submissions_per_minute, $2<=max_priority AND (cardinality(allowed_queues)=0 OR $3::text[]<@allowed_queues) FROM applications WHERE id=$1 FOR NO KEY UPDATE", owner, top, names).Scan(&budget, &permitted); err != nil {
			return err
		}
		if !permitted {
			return ErrPolicy
		}
		if budget > 0 {
			var exceeded bool
			if err := tx.QueryRow(ctx, "SELECT count(*)>$2 FROM jobs WHERE application_id=$1 AND created_at>=statement_timestamp()-interval '1 minute'", owner, budget).Scan(&exceeded); err != nil {
				return err
			}
			if exceeded {
				return ErrCapacity
			}
		}
		return checkCapacity(ctx, tx, limit)
	})
	if errors.Is(err, ErrConflict) {
		q.Metrics.Conflicts.Inc()
	}
	if err != nil {
		return "", false, err
	}
	if created {
		q.Metrics.Submitted.Add(float64(len(w.Nodes)))
	}
	return id, created, nil
}

type WorkflowJob struct {
	ID        string     `json:"id"`
	Key       string     `json:"key"`
	After     []string   `json:"after"`
	Kind      string     `json:"type"`
	Queue     string     `json:"queue"`
	Status    string     `json:"status"`
	Waiting   int32      `json:"waiting_on"`
	Attempts  int32      `json:"attempt_count"`
	Max       int32      `json:"max_attempts"`
	Scheduled time.Time  `json:"scheduled_at"`
	Started   *time.Time `json:"started_at"`
	Completed *time.Time `json:"completed_at"`
}

type Workflow struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Status    string           `json:"status"`
	Created   time.Time        `json:"created_at"`
	Completed *time.Time       `json:"completed_at"`
	Counts    map[string]int64 `json:"counts"`
	// Critical lists the chain of jobs that decided the finish time.
	Critical []string      `json:"critical_path,omitempty"`
	Jobs     []WorkflowJob `json:"jobs,omitempty"`
}

// A dead or cancelled prerequisite holds its descendants. Other branches keep
// running, so the workflow is only settled once nothing can start.
const workflowSummary = `SELECT w.id::text,w.name,w.created_at,
 CASE WHEN n.succeeded=n.total THEN 'succeeded' WHEN n.moving>0 THEN 'running' WHEN n.dead>0 THEN 'failed' ELSE 'cancelled' END,
 CASE WHEN n.succeeded=n.total THEN n.finished END,n.queued,n.running,n.succeeded,n.dead,n.cancelled
 FROM workflows w CROSS JOIN LATERAL (SELECT count(*) AS total,count(*) FILTER(WHERE state='queued') AS queued,
 count(*) FILTER(WHERE state='running') AS running,count(*) FILTER(WHERE state='succeeded') AS succeeded,
 count(*) FILTER(WHERE state='dead') AS dead,count(*) FILTER(WHERE state='cancelled') AS cancelled,
 count(*) FILTER(WHERE state='running' OR state='queued' AND unmet=0) AS moving,max(completed_at) AS finished
 FROM jobs WHERE workflow_id=w.id) n WHERE w.application_id=$1 `

func scanWorkflow(row pgx.CollectableRow) (Workflow, error) {
	var w Workflow
	var queued, running, succeeded, dead, cancelled int64
	err := row.Scan(&w.ID, &w.Name, &w.Created, &w.Status, &w.Completed, &queued, &running, &succeeded, &dead, &cancelled)
	w.Counts = map[string]int64{"queued": queued, "running": running, "succeeded": succeeded, "dead": dead, "cancelled": cancelled}
	return w, err
}

func (q *Queue) Workflows(ctx context.Context, after *Cursor, limit int) ([]Workflow, error) {
	var created *time.Time
	var id *string
	if after != nil {
		created, id = &after.Created, &after.ID
	}
	rows, err := q.pool.Query(ctx, workflowSummary+`AND ($2::timestamptz IS NULL OR (w.created_at,w.id)<($2,$3::uuid)) ORDER BY w.created_at DESC,w.id DESC LIMIT $4`, application.ID(ctx), created, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanWorkflow)
}

func (q *Queue) Workflow(ctx context.Context, id string) (Workflow, error) {
	var w Workflow
	// One snapshot keeps the summary and its jobs consistent.
	err := pgx.BeginTxFunc(ctx, q.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, workflowSummary+"AND w.id=$2", application.ID(ctx), id)
		if err != nil {
			return err
		}
		if w, err = pgx.CollectExactlyOneRow(rows, scanWorkflow); errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkflowMissing
		} else if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT j.id::text,j.workflow_key,coalesce((SELECT array_agg(p.workflow_key ORDER BY p.workflow_key) FROM workflow_edges e JOIN jobs p ON p.id=e.parent_id WHERE e.child_id=j.id),'{}'),
 j.kind,j.queue_name,j.state,j.unmet,j.attempt_count,j.max_attempts,j.available_at,(SELECT min(started_at) FROM job_attempts WHERE job_id=j.id),j.completed_at
 FROM jobs j WHERE j.workflow_id=$1 ORDER BY j.workflow_key`, id)
		if err != nil {
			return err
		}
		w.Jobs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkflowJob, error) {
			var j WorkflowJob
			err := row.Scan(&j.ID, &j.Key, &j.After, &j.Kind, &j.Queue, &j.Status, &j.Waiting, &j.Attempts, &j.Max, &j.Scheduled, &j.Started, &j.Completed)
			return j, err
		})
		return err
	})
	if err == nil && w.Status == "succeeded" {
		w.Critical = criticalPath(w.Jobs)
	}
	return w, err
}

// criticalPath walks back from the last job to finish, each time taking the
// prerequisite that finished last. Speeding up any other job cannot help first.
func criticalPath(jobs []WorkflowJob) []string {
	byKey := make(map[string]WorkflowJob, len(jobs))
	var at WorkflowJob
	for _, j := range jobs {
		byKey[j.Key] = j
		if j.Completed != nil && (at.Completed == nil || j.Completed.After(*at.Completed)) {
			at = j
		}
	}
	var path []string
	for at.Key != "" {
		path = append(path, at.Key)
		var next WorkflowJob
		for _, key := range at.After {
			if p := byKey[key]; p.Completed != nil && (next.Completed == nil || p.Completed.After(*next.Completed)) {
				next = p
			}
		}
		at = next
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path
}

// CancelWorkflow stops work that has not started. Running jobs finish normally.
func (q *Queue) CancelWorkflow(ctx context.Context, id string) (Workflow, error) {
	return q.changeWorkflow(ctx, id, 0, `UPDATE jobs SET state='cancelled',updated_at=now() WHERE id IN
 (SELECT id FROM jobs WHERE workflow_id=$1 AND state='queued' ORDER BY id FOR UPDATE)`)
}

// RetryWorkflow gives every dead job one more attempt. Finished jobs are kept.
func (q *Queue) RetryWorkflow(ctx context.Context, id string, limit int) (Workflow, error) {
	return q.changeWorkflow(ctx, id, limit, `UPDATE jobs SET state='queued',original_max_attempts=coalesce(original_max_attempts,max_attempts),
 max_attempts=max_attempts+1,available_at=now(),updated_at=now() WHERE id IN
 (SELECT id FROM jobs WHERE workflow_id=$1 AND state='dead' AND max_attempts<2147483647 ORDER BY id FOR UPDATE)`)
}

func (q *Queue) changeWorkflow(ctx context.Context, id string, limit int, sql string) (Workflow, error) {
	err := pgx.BeginTxFunc(ctx, q.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := application.BindActor(ctx, tx); err != nil {
			return err
		}
		if err := admissionLock(ctx, tx, limit); err != nil {
			return err
		}
		var owned bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM workflows WHERE id=$1 AND application_id=$2)", id, application.ID(ctx)).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			return ErrWorkflowMissing
		}
		tag, err := tx.Exec(ctx, sql, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrTransition
		}
		return checkCapacity(ctx, tx, limit)
	})
	if err != nil {
		return Workflow{}, err
	}
	return q.Workflow(ctx, id)
}
