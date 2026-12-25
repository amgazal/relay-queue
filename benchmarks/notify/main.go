// Command notify compares polling with PostgreSQL wake-ups using the worker's
// default 250 ms interval. Each run gets a fresh schema and the order alternates.
//
//	RELAY_TEST_DATABASE_URL=... go run ./benchmarks/notify > benchmarks/notify.json
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/amgazal/relay-queue/internal/queue"
	"github.com/amgazal/relay-queue/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
	dto "github.com/prometheus/client_model/go"
)

const (
	workers, slots = 4, 4
	repeats        = 5
	paced          = 400
	pace           = 50 * time.Millisecond
	burst          = 4000
	chains         = 60
	stages         = 5
	idleFor        = 5 * time.Second
)

type result struct {
	Mode                string  `json:"mode"`
	IdleClaimsPerSecond float64 `json:"idle_claims_per_second"`
	PickupP50           float64 `json:"pickup_p50_ms"`
	PickupP95           float64 `json:"pickup_p95_ms"`
	PickupP99           float64 `json:"pickup_p99_ms"`
	WorkflowP50         float64 `json:"five_stage_workflow_p50_ms"`
	WorkflowP95         float64 `json:"five_stage_workflow_p95_ms"`
	BurstPerSecond      float64 `json:"burst_completions_per_second"`
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, os.Getenv("RELAY_TEST_DATABASE_URL"))
	must(err)
	defer admin.Close()
	var version string
	must(admin.QueryRow(ctx, "SHOW server_version").Scan(&version))
	var runs []result
	for i := range repeats {
		order := []bool{false, true}
		if i%2 == 1 {
			slices.Reverse(order)
		}
		for _, notify := range order {
			r := measure(ctx, admin, fmt.Sprintf("notify_bench_%d", time.Now().UnixNano()), notify)
			fmt.Fprintf(os.Stderr, "%+v\n", r)
			runs = append(runs, r)
		}
	}
	summary := map[string]result{}
	for _, mode := range []string{"polling", "notify"} {
		pick := func(get func(result) float64) float64 {
			var values []float64
			for _, r := range runs {
				if r.Mode == mode {
					values = append(values, get(r))
				}
			}
			slices.Sort(values)
			return values[len(values)/2]
		}
		summary[mode] = result{mode, pick(func(r result) float64 { return r.IdleClaimsPerSecond }), pick(func(r result) float64 { return r.PickupP50 }),
			pick(func(r result) float64 { return r.PickupP95 }), pick(func(r result) float64 { return r.PickupP99 }),
			pick(func(r result) float64 { return r.WorkflowP50 }), pick(func(r result) float64 { return r.WorkflowP95 }), pick(func(r result) float64 { return r.BurstPerSecond })}
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	must(out.Encode(map[string]any{
		"measured_at": time.Now().UTC().Format(time.DateOnly), "postgres": version, "go": runtime.Version(), "platform": runtime.GOOS + "/" + runtime.GOARCH, "cpus": runtime.NumCPU(),
		"settings": map[string]any{"workers": workers, "slots": slots, "poll_ms": 250, "paced_jobs": paced, "pace_ms": pace.Milliseconds(), "burst_jobs": burst, "workflows": chains, "repeats": repeats},
		"medians":  summary, "runs": runs,
	}))
}

func measure(ctx context.Context, admin *pgxpool.Pool, schema string, notify bool) result {
	_, err := admin.Exec(ctx, "CREATE SCHEMA "+schema)
	must(err)
	defer func() { _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); must(err) }()
	open := func() *pgxpool.Pool {
		c := admin.Config()
		c.ConnConfig.RuntimeParams["search_path"] = schema
		c.MaxConns = 8
		p, err := pgxpool.NewWithConfig(ctx, c)
		must(err)
		return p
	}
	client := open()
	defer client.Close()
	files, err := filepath.Glob("migrations/*.sql")
	must(err)
	for _, file := range files {
		sql, err := os.ReadFile(file)
		must(err)
		_, err = client.Exec(ctx, string(sql))
		must(err)
	}
	running, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var queues []*queue.Queue
	noop := worker.Registry{"noop": func(context.Context, json.RawMessage) error { return nil }}
	for i := range workers {
		p := open()
		defer p.Close()
		q := queue.New(p)
		queues = append(queues, q)
		w, err := worker.New(q, worker.Config{ID: fmt.Sprint("w", i), Concurrency: slots, Lease: 30 * time.Second, Poll: 250 * time.Millisecond, Reap: 5 * time.Second, Timeout: time.Minute, Grace: 20 * time.Second, Notify: notify}, noop, slog.New(slog.DiscardHandler))
		must(err)
		wg.Go(func() { w.Run(running) })
	}
	defer wg.Wait()
	defer stop()
	time.Sleep(2 * time.Second)

	r := result{Mode: "polling"}
	if notify {
		r.Mode = "notify"
	}
	claims := func() (n uint64) {
		for _, q := range queues {
			var m dto.Metric
			must(q.Metrics.ClaimTime.Write(&m))
			n += m.Histogram.GetSampleCount()
		}
		return n
	}
	before := claims()
	time.Sleep(idleFor)
	r.IdleClaimsPerSecond = float64(claims()-before) / idleFor.Seconds()

	q := queue.New(client)
	drained := func() {
		for {
			var left int
			must(client.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE state IN ('queued','running')").Scan(&left))
			if left == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	tick := time.NewTicker(pace)
	for range paced {
		<-tick.C
		_, err := q.Enqueue(ctx, queue.Submission{Kind: "noop", Payload: []byte("{}")})
		must(err)
	}
	tick.Stop()
	drained()
	must(client.QueryRow(ctx, `SELECT p[1],p[2],p[3] FROM (SELECT percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY extract(epoch FROM a.started_at-j.created_at)*1000) AS p
 FROM jobs j JOIN job_attempts a ON a.job_id=j.id) x`).Scan(&r.PickupP50, &r.PickupP95, &r.PickupP99))

	for i := range chains {
		var nodes []queue.Node
		for s := range stages {
			n := queue.Node{Key: fmt.Sprint("s", s), Submission: queue.Submission{Kind: "noop", Payload: []byte("{}"), Queue: "default", MaxAttempts: 5, RetryInitial: 1, RetryMax: 300}}
			if s > 0 {
				n.After = []string{fmt.Sprint("s", s-1)}
			}
			nodes = append(nodes, n)
		}
		_, _, err := q.SubmitWorkflow(ctx, queue.WorkflowSubmission{Name: fmt.Sprint("chain ", i), Nodes: nodes}, 0)
		must(err)
		time.Sleep(4 * pace)
	}
	drained()
	must(client.QueryRow(ctx, `SELECT p[1],p[2] FROM (SELECT percentile_cont(array[.5,.95]) WITHIN GROUP(ORDER BY extract(epoch FROM done-created_at)*1000) AS p
 FROM (SELECT w.created_at,max(j.completed_at) AS done FROM workflows w JOIN jobs j ON j.workflow_id=w.id GROUP BY w.id) t) x`).Scan(&r.WorkflowP50, &r.WorkflowP95))

	// Submit from 16 callers, one transaction per job, while workers drain.
	var submit sync.WaitGroup
	next := make(chan struct{}, burst)
	for range burst {
		next <- struct{}{}
	}
	close(next)
	began := time.Now()
	for range 16 {
		submit.Go(func() {
			for range next {
				_, err := q.Enqueue(ctx, queue.Submission{Kind: "noop", Payload: []byte("{}"), Priority: 1})
				must(err)
			}
		})
	}
	submit.Wait()
	drained()
	r.BurstPerSecond = burst / time.Since(began).Seconds()
	return r
}
