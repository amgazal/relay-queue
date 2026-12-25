package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/amgazal/relay-queue/internal/queue"
)

// Remote workers are processes in the caller's own code base. They fetch jobs
// here instead of being compiled into Relay, and follow the same lease rules.

const (
	maxClaim = 32
	maxWait  = 20 // seconds; below the idle limits of common proxies
	waiters  = 512
)

var workerName = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,96}$`)

func (s server) claim(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r)
	if !ok {
		return
	}
	in := struct {
		Worker        string
		Queues, Types []string
		Limit         int
		Lease, Wait   int
	}{Queues: []string{"default"}, Limit: 1, Lease: 30}
	valid := decodeFields(data, map[string]any{"worker": &in.Worker, "queues": &in.Queues, "types": &in.Types, "limit": &in.Limit, "lease_seconds": &in.Lease, "wait_seconds": &in.Wait}) &&
		workerName.MatchString(in.Worker) && len(in.Queues) > 0 && len(in.Queues) <= 64 && len(in.Types) > 0 && len(in.Types) <= 128 &&
		in.Limit >= 1 && in.Limit <= maxClaim && in.Lease >= 5 && in.Lease <= 900 && in.Wait >= 0 && in.Wait <= maxWait
	for _, name := range in.Queues {
		valid = valid && queue.ValidRoute(name)
	}
	for _, kind := range in.Types {
		valid = valid && strings.TrimSpace(kind) != "" && len(kind) <= 128
	}
	if !valid {
		bad(w, "Send worker, types and optional queues, limit (1–32), lease_seconds (5–900) and wait_seconds (0–20).")
		return
	}
	deadline := time.Now().Add(time.Duration(in.Wait) * time.Second)
	if in.Wait > 0 {
		select {
		case s.waiting <- struct{}{}:
			defer func() { <-s.waiting }()
		default:
			deadline = time.Now() // Answer now; the client asks again after a pause.
		}
		// The server's usual write limit is shorter than a long wait.
		_ = http.NewResponseController(w).SetWriteDeadline(deadline.Add(10 * time.Second))
	}
	for {
		next := s.hub.Next() // Before looking, so work that arrives meanwhile still wakes this.
		claims, err := s.q.RemoteClaim(r.Context(), "http:"+in.Worker, in.Queues, in.Types, in.Limit, time.Duration(in.Lease)*time.Second)
		if r.Context().Err() != nil {
			return
		}
		if err != nil {
			dbError(w, err)
			return
		}
		left := time.Until(deadline)
		if len(claims) > 0 || left <= 0 {
			jobs := make([]map[string]any, 0, len(claims))
			for _, c := range claims {
				s.q.Metrics.Attempts.Inc()
				jobs = append(jobs, map[string]any{"id": c.Job.ID, "type": c.Job.Kind, "queue": c.Job.Queue, "payload": c.Job.Payload,
					"attempt": c.Job.AttemptCount, "max_attempts": c.Job.MaxAttempts, "lease_token": c.Ownership.Token, "lease_expires_at": c.LeaseExpiresAt})
			}
			write(w, 200, map[string]any{"jobs": jobs})
			return
		}
		timer := time.NewTimer(min(left, time.Second))
		select {
		case <-r.Context().Done():
		case <-next:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (s server) settle(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	data, ok := readBody(w, r)
	if !ok {
		return
	}
	var token, message string
	var result json.RawMessage
	lease, retry := 30, true
	fields := map[string]any{"lease_token": &token}
	action := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	switch action {
	case "heartbeat":
		fields["lease_seconds"] = &lease
	case "complete":
		fields["result"] = &result
	case "fail":
		fields["error"], fields["retry"] = &message, &retry
	}
	if !uuid(id) || !decodeFields(data, fields) || !uuid(token) || lease < 5 || lease > 900 || len(message) > 4096 || (action == "fail" && strings.TrimSpace(message) == "") {
		bad(w, "Check the job ID, lease_token and fields for this action.")
		return
	}
	if len(result) > queue.MaxResult {
		problem(w, 413, "RESULT_TOO_LARGE", "A result can be at most 64 KiB. Store larger output yourself and return a reference.")
		return
	}
	owned, err := s.q.Remote(r.Context(), id, token)
	var until time.Time
	if err == nil {
		switch action {
		case "heartbeat":
			until, err = s.q.Heartbeat(r.Context(), owned, time.Duration(lease)*time.Second)
		case "complete":
			if len(result) == 0 {
				err = s.q.Complete(r.Context(), owned)
			} else {
				err = s.q.CompleteWith(r.Context(), owned, result)
			}
		case "fail":
			if retry {
				err = s.q.Fail(r.Context(), owned, message)
			} else {
				err = s.q.FailPermanent(r.Context(), owned, message)
			}
		}
	}
	if errors.Is(err, queue.ErrLeaseLost) {
		problem(w, 409, "LEASE_LOST", "This claim ended. Stop work on the job; Relay has recovered it or will retry it.")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	if action == "heartbeat" {
		write(w, 200, map[string]any{"lease_expires_at": until})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
