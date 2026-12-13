package main

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/amgazal/relay-queue/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// Observation is best effort. Never use a heartbeat to release a job lease.
func observeWorkers(ctx context.Context, pool *pgxpool.Pool, cfg worker.Config, active prometheus.Gauge) func() {
	instance := rand.Text()
	done, joined := make(chan struct{}), make(chan struct{})
	report := func(state string) {
		deadline, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
		defer cancel()
		var metric dto.Metric
		if active.Write(&metric) != nil {
			return
		}
		_, _ = pool.Exec(deadline, `INSERT INTO worker_instances(instance,worker,version,capacity,active,status)
 VALUES($1,$2,'phase17',$3,$4,$5) ON CONFLICT(instance) DO UPDATE
 SET active=excluded.active,status=excluded.status,last_seen=clock_timestamp()`, instance, cfg.ID, cfg.Concurrency, int(metric.GetGauge().GetValue()), state)
	}
	go func() {
		defer close(joined)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		state, shutdown := "reporting", ctx.Done()
		for {
			report(state)
			select {
			case <-shutdown:
				state, shutdown = "draining", nil
			case <-ticker.C:
			case <-done:
				report("stopped")
				return
			}
		}
	}()
	return func() { close(done); <-joined }
}
