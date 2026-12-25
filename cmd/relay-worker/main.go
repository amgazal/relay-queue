package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/amgazal/relay-queue/internal/metrics"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/amgazal/relay-queue/internal/database"
	"github.com/amgazal/relay-queue/internal/queue"
	"github.com/amgazal/relay-queue/internal/webhook"
	"github.com/amgazal/relay-queue/internal/worker"
	"github.com/prometheus/client_golang/prometheus"
)

func config() (worker.Config, error) {
	c := worker.Config{ID: os.Getenv("RELAY_WORKER_ID"), Concurrency: 4, Lease: 30 * time.Second, Poll: 250 * time.Millisecond, Reap: 5 * time.Second, Timeout: time.Minute, Grace: 20 * time.Second, Notify: true}
	if c.ID == "" {
		c.ID = rand.Text()
	}
	if v, ok := os.LookupEnv("RELAY_CONCURRENCY"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, errors.New("RELAY_CONCURRENCY must be a positive integer")
		}
		c.Concurrency = n
	}
	for name, target := range map[string]*time.Duration{"RELAY_LEASE": &c.Lease, "RELAY_POLL_INTERVAL": &c.Poll, "RELAY_REAP_INTERVAL": &c.Reap, "RELAY_HANDLER_TIMEOUT": &c.Timeout, "RELAY_SHUTDOWN_GRACE": &c.Grace} {
		if v, ok := os.LookupEnv(name); ok {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return c, fmt.Errorf("%s requires a positive duration", name)
			}
			*target = d
		}
	}
	if v, ok := os.LookupEnv("RELAY_NOTIFY"); ok {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return c, errors.New("RELAY_NOTIFY must be true or false")
		}
		c.Notify = on
	}
	return c, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
func demos() worker.Registry {
	return worker.Registry{
		"demo.noop":  func(context.Context, json.RawMessage) error { return nil },
		"demo.sleep": func(ctx context.Context, _ json.RawMessage) error { return sleep(ctx, 50*time.Millisecond) },
		"demo.fail":  func(context.Context, json.RawMessage) error { return errors.New("intentional demonstration failure") },
		"demo.wait": func(ctx context.Context, p json.RawMessage) error {
			var in struct{ Duration string }
			if err := json.Unmarshal(p, &in); err != nil {
				return err
			}
			d, err := time.ParseDuration(in.Duration)
			if err != nil || d < 0 {
				return errors.New("duration must be a nonnegative Go duration")
			}
			return sleep(ctx, d)
		},
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	cfg, err := config()
	if err != nil {
		return err
	}
	pool, err := database.Open(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	m := metrics.New(nil)
	m.ObservePool(pool)
	capacity := prometheus.NewGauge(prometheus.GaugeOpts{Name: "relay_worker_concurrency", Help: "Configured execution slots for this worker.", ConstLabels: prometheus.Labels{"worker": cfg.ID}})
	capacity.Set(float64(cfg.Concurrency))
	m.Registry.MustRegister(capacity)
	newSender := webhook.NewSender
	if os.Getenv("RELAY_ENV") == "production" {
		newSender = webhook.NewScopedSender
	}
	destinations, err := database.Secret("RELAY_WEBHOOK_DESTINATIONS")
	if err != nil {
		return err
	}
	sender, err := newSender(destinations, m)
	if err != nil {
		return err
	}
	defer sender.Close()
	handlers := demos()
	handlers[webhook.Kind] = sender.Deliver
	q := queue.WithMetrics(pool, m)
	if routes := os.Getenv("RELAY_QUEUES"); routes != "" {
		q.Routes = strings.Split(routes, ",")
		for _, route := range q.Routes {
			if !queue.ValidRoute(route) {
				return errors.New("invalid RELAY_QUEUES")
			}
		}
	}
	// Leave other types for the application's own workers.
	q.Kinds = slices.Sorted(maps.Keys(handlers))
	w, err := worker.New(q, cfg, handlers, log)
	if err != nil {
		return err
	}
	if !database.Ready(ctx, pool) {
		return errors.New("PostgreSQL or schema not ready")
	}
	m.Ready = func(probe context.Context) bool { return ctx.Err() == nil && database.Ready(probe, pool) }
	closeMetrics, err := m.Listen(os.Getenv("RELAY_WORKER_METRICS_ADDR"), log)
	if err != nil {
		return err
	}
	defer closeMetrics()
	defer observeWorkers(ctx, pool, cfg, m.Active)()
	w.Run(ctx)
	return nil
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "hosted" && os.Getenv("RELAY_ENV") != "production" {
		slog.Error("hosted image requires production configuration")
		os.Exit(1)
	}
	if len(os.Args) == 2 && os.Args[1] == "ready" {
		client := http.Client{Timeout: 2 * time.Second}
		res, err := client.Get("http://127.0.0.1:9092/readyz")
		if err != nil {
			os.Exit(1)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("component", "worker")
	if err := run(ctx, log); err != nil && ctx.Err() == nil {
		log.Error("worker startup failed", "error", err)
		os.Exit(1)
	}
}
