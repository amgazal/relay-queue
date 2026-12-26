package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/amgazal/relay-queue/internal/metrics"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/amgazal/relay-queue/internal/api"
	"github.com/amgazal/relay-queue/internal/database"
	"github.com/amgazal/relay-queue/internal/queue"
	"github.com/amgazal/relay-queue/internal/scheduler"
	"github.com/amgazal/relay-queue/migrations"
)

func policy() (api.Policy, error) {
	var p api.Policy
	var err error
	if v, ok := os.LookupEnv("RELAY_MAX_IN_FLIGHT"); ok {
		p.MaxInFlight, err = strconv.Atoi(v)
		if err != nil || p.MaxInFlight < 1 {
			return p, errors.New("invalid RELAY_MAX_IN_FLIGHT")
		}
	}
	if v, ok := os.LookupEnv("RELAY_WEBHOOKS_ONLY"); ok {
		p.WebhooksOnly, err = strconv.ParseBool(v)
		if err != nil {
			return p, errors.New("invalid RELAY_WEBHOOKS_ONLY")
		}
	}
	return p, nil
}

func run(ctx context.Context, log *slog.Logger) error {
	pool, err := database.Open(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if os.Getenv("RELAY_ENV") == "production" && os.Getenv("RELAY_API_KEY") != "" {
		return errors.New("use issued application credentials in production")
	}
	limit := 0
	if raw, ok := os.LookupEnv("RELAY_MAX_ACTIVE_JOBS"); ok {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 0 {
			return errors.New("invalid RELAY_MAX_ACTIVE_JOBS")
		}
	}
	if on, _ := strconv.ParseBool(os.Getenv("RELAY_AUTO_MIGRATE")); on {
		added, err := migrations.Apply(ctx, pool)
		if err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		log.Info("schema ready", "component", "migrations", "added", len(added))
	}
	m := metrics.New(pool)
	p, err := policy()
	if err != nil {
		return err
	}
	p.Observer, err = database.Secret("RELAY_OBSERVER_TOKEN")
	if err != nil {
		return err
	}
	if os.Getenv("RELAY_API_KEY") == "local-development-key" {
		log.Warn("using the public quick start key; set RELAY_API_KEY or run relay-admin setup before anyone else can reach this server", "component", "api")
	}
	p.Hub = queue.NewHub()
	handler, err := api.WithPolicy(pool, os.Getenv("RELAY_API_KEY"), limit, log.With("component", "api"), m, p)
	if err != nil {
		return fmt.Errorf("check RELAY_API_KEY: %w", err)
	}
	addr := os.Getenv("RELAY_API_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	srv := http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	interval := time.Second
	if value, ok := os.LookupEnv("RELAY_SCHEDULER_INTERVAL"); ok {
		interval, err = time.ParseDuration(value)
		if err != nil || interval < time.Millisecond {
			return errors.New("RELAY_SCHEDULER_INTERVAL must be at least 1ms")
		}
	}
	metricsAddr, configured := os.LookupEnv("RELAY_API_METRICS_ADDR")
	if !configured {
		metricsAddr = "127.0.0.1:9091"
	}
	closeMetrics, err := m.Listen(metricsAddr, log)
	if err != nil {
		return err
	}
	defer closeMetrics()
	if !database.Ready(ctx, pool) {
		return errors.New("PostgreSQL or schema not ready")
	}
	scheduling, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		scheduler.WithMetrics(pool, limit, m).Run(scheduling, interval, log.With("component", "scheduler"))
	}()
	defer func() { stop(); <-stopped }()
	remote := queue.WithMetrics(pool, m)
	if !p.WebhooksOnly {
		go p.Hub.Run(scheduling, remote)
	}
	// Without this, a deployment with only remote workers would never recover
	// a job whose worker died.
	go recoverLeases(scheduling, remote, log.With("component", "recovery"))
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(drain); err != nil {
		_ = srv.Close()
		return err
	}
	return nil
}
func recoverLeases(ctx context.Context, q *queue.Queue, log *slog.Logger) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		n, err := q.ReapExpired(ctx, 100)
		if err != nil && ctx.Err() == nil {
			log.Warn("recovery failed", "error_category", "database")
		} else if n > 0 {
			log.Info("expired leases recovered", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hosted" && os.Getenv("RELAY_ENV") != "production" {
		slog.Error("hosted image requires production configuration")
		os.Exit(1)
	}
	if len(os.Args) == 2 && os.Args[1] == "ready" {
		client := http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://127.0.0.1:8080/readyz")
		if err != nil {
			os.Exit(1)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(ctx, log); err != nil {
		log.Error("API stopped", "component", "api", "error_category", "startup_or_listener", "error", err)
		os.Exit(1)
	}
}
