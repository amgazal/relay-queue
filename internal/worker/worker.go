// Package worker executes registered handlers against a durable Relay queue.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/amgazal/relay-queue/internal/application"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amgazal/relay-queue/internal/queue"
)

// ErrPermanent marks a handler failure that another automatic attempt cannot resolve.
var ErrPermanent = errors.New("permanent failure")

type Handler func(context.Context, json.RawMessage) error
type Registry map[string]Handler

type Config struct {
	ID                                string
	Concurrency                       int
	Lease, Poll, Reap, Timeout, Grace time.Duration
	// Notify wakes idle slots from PostgreSQL. One slot still polls for work
	// that becomes due with time, and every slot polls while disconnected.
	Notify bool
}

type Worker struct {
	q        *queue.Queue
	cfg      Config
	handlers Registry
	log      *slog.Logger

	wake      chan struct{} // one token per slot worth waking
	scout     chan struct{} // held by the one idle slot that polls
	listening atomic.Bool
}

func New(q *queue.Queue, c Config, handlers Registry, log *slog.Logger) (*Worker, error) {
	if q == nil || log == nil || strings.TrimSpace(c.ID) == "" || c.Concurrency < 1 || c.Lease < 3*time.Microsecond || c.Poll <= 0 || c.Reap <= 0 || c.Timeout <= 0 || c.Grace <= 0 {
		return nil, errors.New("worker requires queue, logger, ID, positive concurrency and durations, and lease >= 3us")
	}
	for kind, h := range handlers {
		if strings.TrimSpace(kind) == "" || h == nil {
			return nil, fmt.Errorf("invalid handler registration %q", kind)
		}
	}
	return &Worker{q: q, cfg: c, handlers: maps.Clone(handlers), log: log.With("worker_id", c.ID),
		wake: make(chan struct{}, c.Concurrency), scout: make(chan struct{}, 1)}, nil
}

func (w *Worker) Run(ctx context.Context) {
	active, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	var wg sync.WaitGroup
	wg.Go(func() { w.recoverExpired(ctx) })
	if w.cfg.Notify {
		wg.Go(func() { w.listen(ctx) })
	}
	for range w.cfg.Concurrency {
		wg.Go(func() { w.slot(ctx, active) })
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	w.log.Info("worker started", "concurrency", w.cfg.Concurrency)
	<-ctx.Done()
	w.log.Info("worker draining")
	select {
	case <-done:
		w.log.Info("worker drained")
	case <-time.After(w.cfg.Grace):
		stop()
		w.log.Warn("grace period expired")
	}
}

// Slow empty scans can dominate database time behind a dense held prefix.
// Limit their duty cycle per slot. No state is cached across polls.
func idleDelay(poll, elapsed time.Duration) time.Duration {
	if elapsed < 5*time.Millisecond {
		return poll
	}
	return max(poll, 4*min(elapsed, 25*time.Millisecond))
}

func (w *Worker) slot(poll, active context.Context) {
	for poll.Err() == nil {
		started := time.Now()
		claims, err := w.q.Claim(poll, w.cfg.ID, 1, w.cfg.Lease)
		if poll.Err() != nil {
			return
		}
		if err == nil && len(claims) > 0 {
			// More may be ready behind this job. Let one more idle slot look.
			w.nudge()
			w.execute(active, claims[0])
			continue
		}
		if err != nil {
			w.log.Error("claim failed", "error_category", "database")
		}
		if !w.idle(poll, idleDelay(w.cfg.Poll, time.Since(started))) {
			return
		}
	}
}

// Without notifications every idle slot polls. With them a single scout polls
// at the same interval and the rest sleep until woken. The long timer is a
// safety net for a connection that has failed silently.
const idleBackstop = 15 * time.Second

func (w *Worker) idle(ctx context.Context, delay time.Duration) bool {
	if w.listening.Load() {
		select {
		case w.scout <- struct{}{}:
			defer func() { <-w.scout }()
		default:
			delay = max(delay, idleBackstop)
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	case <-w.wake:
	}
	return true
}

func (w *Worker) nudge() {
	if !w.cfg.Notify {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) listen(ctx context.Context) {
	for ctx.Err() == nil {
		err := w.q.Listen(ctx, func() {
			w.listening.Store(true)
			w.nudge()
		})
		// Sleeping slots must resume polling, so wake them all.
		if w.listening.Swap(false) {
			for range w.cfg.Concurrency {
				w.nudge()
			}
		}
		if ctx.Err() != nil {
			return
		}
		w.log.Warn("notifications unavailable; polling", "error_category", "database", "connected", err == nil)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (w *Worker) recoverExpired(ctx context.Context) {
	ticker := time.NewTicker(w.cfg.Reap)
	defer ticker.Stop()
	for ctx.Err() == nil {
		n, err := w.q.ReapExpired(ctx, w.cfg.Concurrency)
		if err != nil && ctx.Err() == nil {
			w.log.Error("recovery failed", "error_category", "database")
		} else if n > 0 {
			w.log.Info("expired leases recovered", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func invoke(ctx context.Context, handlers Registry, job queue.Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			// Attempt errors are visible through the application API.
			err = errors.New("handler panic")
		}
	}()
	h := handlers[job.Kind]
	if h == nil {
		return fmt.Errorf("unregistered job type %q", job.Kind)
	}
	return h(ctx, job.Payload)
}

func (w *Worker) execute(active context.Context, c queue.Claim) {
	log := w.log.With("job_id", c.Job.ID, "attempt", c.Job.AttemptCount, "job_type", c.Job.Kind)
	// Reconfirm ownership before dispatch in case the claim response was delayed.
	renew := func(ctx context.Context) error {
		call, cancel := context.WithTimeout(ctx, w.cfg.Lease/3)
		defer cancel()
		_, err := w.q.Heartbeat(call, c.Ownership, w.cfg.Lease)
		return err
	}
	if err := renew(active); err != nil {
		log.Warn("cannot confirm lease", "error_category", "lease")
		return
	}
	run, cancel := context.WithTimeout(application.WithID(active, c.Job.ApplicationID), w.cfg.Timeout)
	defer cancel()
	m := w.q.Metrics
	timedOut := sync.OnceFunc(func() { m.Timeouts.Inc() })
	finished := make(chan struct{})
	renewed := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(w.cfg.Lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-finished:
				renewed <- nil
				return
			case <-run.Done():
				if errors.Is(run.Err(), context.DeadlineExceeded) {
					timedOut()
				}
				renewed <- nil
				return
			case <-ticker.C:
				if err := renew(active); err != nil {
					cancel()
					renewed <- err
					return
				}
			}
		}
	}()
	log.Debug("handler started")
	m.Attempts.Inc()
	m.Active.Inc()
	start := time.Now()
	err := invoke(run, w.handlers, c.Job)
	m.Active.Dec()
	m.HandlerTime.Observe(time.Since(start).Seconds())
	close(finished)
	if lost := <-renewed; lost != nil {
		log.Warn("lease renewal failed; abandoning attempt", "error_category", "lease")
		return
	}
	if active.Err() != nil {
		return
	}
	if run.Err() != nil {
		err = run.Err()
		if errors.Is(err, context.DeadlineExceeded) {
			timedOut()
		}
	}
	final, stop := context.WithTimeout(active, w.cfg.Lease/3)
	defer stop()
	if err != nil {
		fail := w.q.Fail
		if errors.Is(err, ErrPermanent) {
			fail = w.q.FailPermanent
		}
		if dbErr := fail(final, c.Ownership, err.Error()); dbErr != nil {
			log.Warn("failure could not be recorded", "error_category", "finalization")
			return
		}
		log.Warn("handler failed", "error_category", "handler")
		return
	}
	if err = w.q.Complete(final, c.Ownership); err != nil {
		log.Warn("completion could not be recorded", "error_category", "finalization")
		return
	}
	log.Debug("job completed")
}
