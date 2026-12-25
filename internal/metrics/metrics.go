// Package metrics owns a single Relay process's Prometheus collectors.
package metrics

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

type Metrics struct {
	AuthTime, TransactionTime, BeginTime, InsertTime, PolicyTime                          prometheus.Histogram
	Ready                                                                                 func(context.Context) bool
	WebhookResults                                                                        *prometheus.CounterVec
	WebhookDuration                                                                       prometheus.Histogram
	SignatureFailures                                                                     prometheus.Counter
	Registry                                                                              *prometheus.Registry
	Exhausted                                                                             prometheus.Counter
	Submitted, Conflicts, Attempts, Completed, Failed, RenewFailures, Recovered, Timeouts prometheus.Counter
	Wakeups                                                                               prometheus.Counter
	Listening                                                                             prometheus.Gauge
	Dispatched, DispatchFailures, Skipped                                                 prometheus.Counter
	Retries, Requests                                                                     *prometheus.CounterVec
	ClaimTime, HandlerTime, DispatchTime                                                  prometheus.Histogram
	RequestTime                                                                           *prometheus.HistogramVec
	Active                                                                                prometheus.Gauge
}

// Pass a pool on API targets to include a database-wide snapshot on scrape.
func New(pool *pgxpool.Pool) *Metrics {
	r := prometheus.NewRegistry()
	counter := func(name, help string) prometheus.Counter {
		c := prometheus.NewCounter(prometheus.CounterOpts{Namespace: "relay", Name: name, Help: help})
		r.MustRegister(c)
		return c
	}
	histogram := func(name, help string) prometheus.Histogram {
		h := prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: "relay", Name: name, Help: help, Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300}})
		r.MustRegister(h)
		return h
	}
	m := &Metrics{Registry: r,
		AuthTime:          histogram("auth_lookup_seconds", "Authentication connection acquisition and lookup."),
		TransactionTime:   histogram("submit_transaction_seconds", "Submission including pool acquisition and commit or rollback."),
		BeginTime:         histogram("submit_begin_seconds", "Pool acquisition and BEGIN for job submissions."),
		InsertTime:        histogram("submit_write_seconds", "Submission validation, admission, insertion or replay lookup."),
		PolicyTime:        histogram("submit_policy_seconds", "Application row lock and policy query."),
		WebhookResults:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "relay_webhook_deliveries_total", Help: "Completed handler invocations by delivery result."}, []string{"outcome"}),
		WebhookDuration:   histogram("webhook_delivery_duration_seconds", "Duration of webhook delivery invocations."),
		SignatureFailures: counter("webhook_signature_failures_total", "Rejected receiver authentication checks."),
		Exhausted:         counter("retry_exhaustions_total", "Retryable failures and expired leases that exhausted the attempt budget."),
		Submitted:         counter("jobs_submitted_total", "Newly committed job records."),
		Conflicts:         counter("submission_conflicts_total", "Conflicting submissions using an existing key."),
		Attempts:          counter("execution_attempts_total", "Handler dispatches started."),
		Completed:         counter("jobs_completed_total", "Committed successful completions."),
		Failed:            counter("failed_attempts_total", "Attempts finalized as failed."),
		RenewFailures:     counter("lease_renewal_failures_total", "Unsuccessful lease confirmations and renewals."),
		Recovered:         counter("expired_attempts_recovered_total", "Expired attempts closed by the reaper."),
		Wakeups:           counter("wakeups_total", "Notifications received for this worker's routes."),
		Listening:         prometheus.NewGauge(prometheus.GaugeOpts{Name: "relay_listening", Help: "Whether the notification connection is up (1) or the worker is only polling (0)."}),
		Timeouts:          counter("worker_timeouts_total", "Handler deadlines reached."),
		Dispatched:        counter("scheduler_occurrences_dispatched_total", "New scheduled jobs committed."),
		DispatchFailures:  counter("scheduler_dispatch_failures_total", "Unsuccessful scheduler operations excluding shutdown cancellation."),
		Skipped:           counter("scheduler_occurrences_skipped_total", "Intervening cron matches skipped by committed advancements."),
		ClaimTime:         histogram("claim_duration_seconds", "Elapsed time of a claim call, including empty polls."),
		HandlerTime:       histogram("handler_duration_seconds", "Time spent invoking the handler."),
		DispatchTime:      histogram("scheduler_operation_duration_seconds", "Time spent checking and dispatching one due schedule."),
		Active:            prometheus.NewGauge(prometheus.GaugeOpts{Name: "relay_active_handlers", Help: "Handler invocations currently executing."}),
		Requests:          prometheus.NewCounterVec(prometheus.CounterOpts{Name: "relay_http_requests_total", Help: "Completed HTTP requests by registered route and response code. Status 401 counts authentication failures."}, []string{"route", "status"}),
		RequestTime:       prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "relay_http_request_duration_seconds", Help: "HTTP request service time."}, []string{"route"}),
		Retries:           prometheus.NewCounterVec(prometheus.CounterOpts{Name: "relay_retries_total", Help: "Committed transitions that return jobs to the queue."}, []string{"reason"}),
	}
	r.MustRegister(m.WebhookResults, m.Listening, m.Active, m.Requests, m.RequestTime, m.Retries)
	if pool != nil {
		r.MustRegister(&snapshot{pool})
		m.ObservePool(pool)
	}
	return m
}

// ObservePool exposes process-local connection use and blocked acquisitions.
func (m *Metrics) ObservePool(pool *pgxpool.Pool) {
	m.Registry.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "relay_db_pool_acquired", Help: "Connections currently acquired."}, func() float64 { return float64(pool.Stat().AcquiredConns()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "relay_db_pool_limit", Help: "Maximum pool connections."}, func() float64 { return float64(pool.Stat().MaxConns()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "relay_db_pool_waits_total", Help: "Successful acquisitions that waited for a connection."}, func() float64 { return float64(pool.Stat().EmptyAcquireCount()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "relay_db_pool_wait_seconds_total", Help: "Time spent waiting on an empty pool."}, func() float64 { return pool.Stat().EmptyAcquireWaitTime().Seconds() }),
	)
}

type snapshot struct{ pool *pgxpool.Pool }

var (
	recovery  = prometheus.NewDesc("relay_recovery_snapshot", "Fleet held jobs, distinct direct blockers, oldest age and recent management actions.", []string{"measure"}, nil)
	storage   = prometheus.NewDesc("relay_database_bytes", "Size of the current PostgreSQL database, including indexes.", nil, nil)
	depth     = prometheus.NewDesc("relay_queue_depth", "Database-wide job count by state.", []string{"state"}, nil)
	oldest    = prometheus.NewDesc("relay_oldest_eligible_age_seconds", "Seconds since the oldest currently eligible job became eligible, or zero.", nil, nil)
	available = prometheus.NewDesc("relay_queue_snapshot_up", "One if the database snapshot was available.", nil, nil)
)

func (s *snapshot) Describe(ch chan<- *prometheus.Desc) {
	ch <- depth
	ch <- oldest
	ch <- available
	ch <- recovery
	ch <- storage
}
func (s *snapshot) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var counts [5]int64
	var age float64
	var size int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state='queued'),count(*) FILTER(WHERE state='running'),count(*) FILTER(WHERE state='succeeded'),count(*) FILTER(WHERE state='dead'),count(*) FILTER(WHERE state='cancelled'),
 (SELECT coalesce(extract(epoch FROM now()-min(greatest(j.available_at,p.completed_at))),0)
 FROM jobs j LEFT JOIN jobs p ON j.predecessor_id=p.id WHERE j.state='queued' AND j.available_at<=now()
 AND j.unmet=0 AND (j.predecessor_id IS NULL OR p.state='succeeded'))::float8, pg_database_size(current_database()) FROM jobs`).Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &age, &size)
	if err == nil {
		var held, failed, cancelled, seconds, actions float64
		err = s.pool.QueryRow(ctx, `SELECT count(*),count(DISTINCT p.id) FILTER(WHERE p.state='dead'),
 count(DISTINCT p.id) FILTER(WHERE p.state='cancelled'),greatest(0,extract(epoch FROM now()-min(j.created_at))),
 (SELECT count(*) FROM management_events e WHERE action IN ('job.retry','job.cancel') AND occurred_at>=now()-interval '1 hour'
 AND EXISTS(SELECT FROM jobs c WHERE c.application_id=e.application_id AND c.predecessor_id=e.resource_id))
 FROM jobs j JOIN jobs p ON p.id=j.predecessor_id WHERE j.state='queued' AND j.predecessor_id IS NOT NULL AND p.state<>'succeeded'`).Scan(&held, &failed, &cancelled, &seconds, &actions)
		if err == nil {
			for label, v := range map[string]float64{"held": held, "dead_parents": failed, "cancelled_parents": cancelled, "oldest_seconds": seconds, "parent_actions_1h": actions} {
				ch <- prometheus.MustNewConstMetric(recovery, prometheus.GaugeValue, v, label)
			}
		}
	}
	if err != nil {
		ch <- prometheus.MustNewConstMetric(available, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(available, prometheus.GaugeValue, 1)
	ch <- prometheus.MustNewConstMetric(storage, prometheus.GaugeValue, float64(size))
	for i, state := range []string{"queued", "running", "succeeded", "dead", "cancelled"} {
		ch <- prometheus.MustNewConstMetric(depth, prometheus.GaugeValue, float64(counts[i]), state)
	}
	ch <- prometheus.MustNewConstMetric(oldest, prometheus.GaugeValue, age)
}
