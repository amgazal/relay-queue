// Package api serves Relay's authenticated HTTP management interface.
package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/amgazal/relay-queue/internal/application"
	"github.com/amgazal/relay-queue/internal/database"
	"github.com/amgazal/relay-queue/internal/metrics"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/amgazal/relay-queue/internal/queue"
	"github.com/amgazal/relay-queue/internal/scheduler"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Policy controls the public surface independently of worker registration.
type Policy struct {
	Observer     string
	MaxInFlight  int
	WebhooksOnly bool
	// Hub wakes requests that are waiting for work. Without one they look every second.
	Hub *queue.Hub
}

type server struct {
	policy    Policy
	q         *queue.Queue
	pool      *pgxpool.Pool
	limit     int
	schedules *scheduler.Scheduler
	hub       *queue.Hub
	waiting   chan struct{}
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, status int, code, message string) {
	write(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func bad(w http.ResponseWriter, msg string) { problem(w, 400, "INVALID_REQUEST", msg) }
func dbError(w http.ResponseWriter, err error) {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg) && pg.Code == "RL404":
		problem(w, 404, "NOT_FOUND", "Predecessor unavailable to this application.")
	case errors.As(err, &pg) && pg.Code == "RL064":
		bad(w, "A dependency path may contain at most 64 links.")
	case errors.Is(err, scheduler.ErrMissing):
		problem(w, 404, "NOT_FOUND", "Schedule does not exist.")
	case errors.Is(err, scheduler.ErrInvalid):
		bad(w, "Invalid recurring schedule.")
	case errors.Is(err, queue.ErrMissing):
		problem(w, 404, "NOT_FOUND", "Job does not exist.")
	case errors.Is(err, queue.ErrInvalid), errors.As(err, &pg) && strings.HasPrefix(pg.Code, "22"):
		bad(w, "Invalid job parameters.")
	case errors.Is(err, queue.ErrConflict):
		problem(w, 409, "IDEMPOTENCY_CONFLICT", "Key already identifies a different submission.")
	case errors.Is(err, queue.ErrTransition):
		problem(w, 409, "INVALID_TRANSITION", "Refresh the job. Only queued jobs can be cancelled and only dead jobs can be retried.")
	case errors.Is(err, queue.ErrPolicy):
		problem(w, 403, "POLICY_DENIED", "Queue or priority exceeds the application policy. Check /v1/overview.")
	case errors.Is(err, queue.ErrCapacity):
		problem(w, 429, "QUEUE_FULL", "Admission limit reached. Check active jobs and application budgets before retrying.")
	default:
		problem(w, 503, "UNAVAILABLE", "Service temporarily unavailable.")
	}
}

type response struct {
	http.ResponseWriter
	status int
}

// Unwrap lets a waiting claim extend its own write deadline.
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *response) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }

func New(pool *pgxpool.Pool, key string, limit int, log *slog.Logger) (http.Handler, error) {
	return WithMetrics(pool, key, limit, log, metrics.New(nil))
}
func WithMetrics(pool *pgxpool.Pool, key string, limit int, log *slog.Logger, m *metrics.Metrics) (http.Handler, error) {
	return WithPolicy(pool, key, limit, log, m, Policy{})
}
func WithPolicy(pool *pgxpool.Pool, key string, limit int, log *slog.Logger, m *metrics.Metrics, policy Policy) (http.Handler, error) {
	if (policy.Observer != "" && (len(policy.Observer) < 32 || policy.Observer == key)) || policy.MaxInFlight < 0 || pool == nil || log == nil || limit < 0 || strings.ContainsAny(key, " \r\n\t") {
		return nil, errors.New("invalid API configuration")
	}
	slots := make(chan struct{}, policy.MaxInFlight)
	if policy.Hub == nil {
		policy.Hub = queue.NewHub()
	}
	s := server{policy, queue.WithMetrics(pool, m), pool, limit, scheduler.WithMetrics(pool, limit, m), policy.Hub, make(chan struct{}, waiters)}
	digest := sha256.Sum256([]byte(key))
	mux := http.NewServeMux()
	routes := make(map[string]bool)
	handle := func(pattern string, h http.HandlerFunc) { routes[pattern] = true; mux.HandleFunc(pattern, h) }
	handle("GET /v1/jobs/{id}/dependencies", s.dependencies)
	handle("GET /v1/audit", s.audit)
	handle("GET /v1/overview", s.overview)
	handle("GET /v1/recovery", s.recovery)
	handle("GET /v1/jobs/{id}/attempts", s.attempts)
	if policy.Observer != "" {
		handle("GET /observer/audit", s.audit)
		handle("GET /observer/retention", s.retention)
		handle("GET /observer", s.observer)
	}
	handle("POST /v1/schedules/{id}/resume", s.schedule)
	handle("PATCH /v1/schedules/{id}", s.schedule)
	handle("POST /v1/schedules", s.createSchedule)
	handle("GET /v1/schedules", s.listSchedules)
	handle("GET /v1/schedules/{id}", s.schedule)
	handle("DELETE /v1/schedules/{id}", s.schedule)
	handle("POST /v1/jobs", s.submit)
	handle("POST /v1/jobs/batch", s.submitBatch)
	handle("GET /v1/jobs", s.list)
	handle("GET /v1/jobs/{id}", s.job)
	handle("POST /v1/jobs/{id}/cancel", s.job)
	handle("POST /v1/jobs/{id}/retry", s.job)
	if !policy.WebhooksOnly {
		handle(claimRoute, s.claim)
		handle("POST /v1/jobs/{id}/heartbeat", s.settle)
		handle("POST /v1/jobs/{id}/complete", s.settle)
		handle("POST /v1/jobs/{id}/fail", s.settle)
	}
	handle("POST /v1/workflows", s.submitWorkflow)
	handle("GET /v1/workflows", s.listWorkflows)
	handle("GET /v1/workflows/{id}", s.workflow)
	handle("POST /v1/workflows/{id}/cancel", s.workflow)
	handle("POST /v1/workflows/{id}/retry", s.workflow)
	handle("GET /v1/stats", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.q.Stats(r.Context())
		if e != nil {
			dbError(w, e)
			return
		}
		write(w, 200, v)
	})
	handle("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { write(w, 200, map[string]string{"status": "alive"}) })
	handle("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if !database.Ready(r.Context(), s.pool) {
			problem(w, 503, "UNAVAILABLE", "Service temporarily unavailable.")
			return
		}
		write(w, 200, map[string]string{"status": "ready"})
	})
	handle("/", func(w http.ResponseWriter, r *http.Request) {
		problem(w, 404, "NOT_FOUND", "Unknown endpoint or method.")
	})
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		w := &response{out, 200}
		w.Header().Set("X-Request-ID", id)
		w.Header().Set("Cache-Control", "no-store")
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				problem(w, 500, "INTERNAL", "Internal server error.")
			}
			route := r.Pattern
			if !routes[route] {
				route = "unmatched"
			}
			m.Requests.WithLabelValues(route, strconv.Itoa(w.status)).Inc()
			m.RequestTime.WithLabelValues(route).Observe(time.Since(start).Seconds())
			level := slog.LevelDebug
			if w.status >= 500 {
				level = slog.LevelWarn
			}
			log.Log(r.Context(), level, "request", "request_id", id, "route", route, "status", w.status, "duration", time.Since(start))
		}()
		// Bound concurrent authentication, body buffering and database work.
		// Keep the cheap liveness probe available during overload.
		// A waiting claim has its own, larger limit.
		polling := r.Method == http.MethodPost && r.URL.Path == "/v1/claims"
		if cap(slots) > 0 && r.URL.Path != "/healthz" && !polling {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				w.Header().Set("Retry-After", "1")
				problem(w, 503, "UNAVAILABLE", "Service temporarily unavailable.")
				return
			}
		}
		budget := 5 * time.Second
		if polling {
			budget += maxWait * time.Second
		}
		ctx, cancel := context.WithTimeout(r.Context(), budget)
		defer cancel()
		if r.URL.Path == "/v1" || strings.HasPrefix(r.URL.Path, "/v1/") {
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			got := sha256.Sum256([]byte(token))
			var owner string
			actor := "legacy"
			if ok && token != "" && len(r.Header.Values("Authorization")) == 1 {
				lookup := time.Now()
				var err error
				if key != "" && subtle.ConstantTimeCompare(got[:], digest[:]) == 1 {
					err = pool.QueryRow(ctx, "SELECT id::text FROM applications WHERE id=$1 AND status='active'", application.Legacy).Scan(&owner)
				} else {
					err = pool.QueryRow(ctx, "SELECT a.id::text,k.id::text FROM application_keys k JOIN applications a ON a.id=k.application_id WHERE k.digest=$1 AND k.revoked_at IS NULL AND a.status='active'", got[:]).Scan(&owner, &actor)
				}
				m.AuthTime.Observe(time.Since(lookup).Seconds())
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					dbError(w, err)
					return
				}
			}
			if owner == "" {
				w.Header().Set("WWW-Authenticate", "Bearer")
				problem(w, 401, "UNAUTHORIZED", "Bearer credential required.")
				return
			}
			ctx = application.WithID(application.WithActor(ctx, actor), owner)
		}
		r = r.WithContext(ctx)
		mux.ServeHTTP(w, r)
	}), nil
}

const claimRoute = "POST /v1/claims"
const bodyLimit = 1 << 20

type submission struct {
	Predecessor      *string
	Initial, Ceiling int32
	Queue            string
	Type             string
	Payload          json.RawMessage
	Priority         int32
	Max              int32
	Delay            int32
	Key              *string
}

// allowedKind accepts any type, because an application can run its own workers.
// A hosted deployment that only delivers webhooks accepts nothing else.
func (s server) allowedKind(kind string) bool {
	return !s.policy.WebhooksOnly || kind == "webhook.deliver"
}
func defaults() submission {
	return submission{Initial: 1, Ceiling: 300, Max: 5, Queue: "default"}
}

// common lists the fields shared by single jobs and workflow jobs.
func (s *submission) common() map[string]any {
	return map[string]any{"queue": &s.Queue, "type": &s.Type, "payload": &s.Payload, "priority": &s.Priority, "retry_initial_seconds": &s.Initial, "retry_max_seconds": &s.Ceiling, "max_attempts": &s.Max, "delay_seconds": &s.Delay}
}
func (s *submission) valid() bool {
	return s.Initial >= 1 && s.Ceiling >= s.Initial && s.Ceiling <= 3600 && queue.ValidRoute(s.Queue) && strings.TrimSpace(s.Type) != "" && len(s.Type) <= 128 && len(s.Payload) > 0 && s.Priority >= -1000 && s.Priority <= 1000 && s.Max >= 1 && s.Max <= 1000 && s.Delay >= 0 && s.Delay <= 31536000
}
func validKey(key *string) bool {
	return key == nil || (strings.TrimSpace(*key) != "" && len(*key) <= 256)
}
func decode(data []byte) (submission, bool) {
	s := defaults()
	fields := s.common()
	fields["predecessor_id"], fields["idempotency_key"] = &s.Predecessor, &s.Key
	ok := decodeFields(data, fields) && s.valid() && validKey(s.Key)
	return s, ok
}
func decodeFields(data []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') || !utf8.Valid(data) {
		return false
	}

	for d.More() {
		k, e := d.Token()
		if e != nil {
			return false
		}
		name, ok := k.(string)
		target, exists := fields[name]
		if !ok || !exists {
			return false
		}
		delete(fields, name)
		var raw json.RawMessage
		if d.Decode(&raw) != nil || (name != "payload" && string(raw) == "null") || json.Unmarshal(raw, target) != nil {
			return false
		}
	}
	_, e = d.Token()
	if e != nil || d.Decode(new(any)) != io.EOF {
		return false
	}
	return true
}
func (s server) submit(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r)
	if !ok {
		return
	}
	input, ok := decode(data)
	if !ok || !s.allowedKind(input.Type) {
		bad(w, "Check type, payload, queue and numeric limits. Retry bounds must satisfy 1 ≤ initial ≤ maximum ≤ 3600.")
		return
	}
	if input.Predecessor != nil && !uuid(*input.Predecessor) {
		bad(w, "Use a predecessor job UUID.")
		return
	}
	j, created, err := s.q.Submit(r.Context(), input.job(), input.Delay, s.limit)
	if err != nil {
		dbError(w, err)
		return
	}
	code := 200
	if created {
		code = 201
	}
	w.Header().Set("Location", "/v1/jobs/"+j.ID)
	response := summary(j)
	if input.Predecessor != nil {
		response["predecessor_id"] = strings.ToLower(*input.Predecessor)
	}
	write(w, code, response)
}

func (s submission) job() queue.Submission {
	return queue.Submission{Predecessor: s.Predecessor, RetryInitial: s.Initial, RetryMax: s.Ceiling, Queue: s.Queue, Kind: s.Type, Payload: s.Payload, Priority: s.Priority, MaxAttempts: s.Max, IdempotencyKey: s.Key}
}

func summary(j queue.Job) map[string]any {
	return map[string]any{"id": j.ID, "queue": j.Queue, "type": j.Kind, "status": j.State, "priority": j.Priority, "attempt_count": j.AttemptCount, "max_attempts": j.MaxAttempts, "scheduled_at": j.AvailableAt}
}

// submitBatch accepts up to 500 jobs and keeps all of them or none.
func (s server) submitBatch(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r)
	if !ok {
		return
	}
	var jobs []json.RawMessage
	if !decodeFields(data, map[string]any{"jobs": &jobs}) || len(jobs) == 0 || len(jobs) > queue.MaxBatch {
		bad(w, fmt.Sprintf("Send {\"jobs\": [...]} with 1 to %d jobs.", queue.MaxBatch))
		return
	}
	items := make([]queue.BatchItem, len(jobs))
	for i, raw := range jobs {
		input := defaults()
		fields := input.common()
		fields["idempotency_key"] = &input.Key
		if !decodeFields(raw, fields) || !input.valid() || !validKey(input.Key) || !s.allowedKind(input.Type) {
			bad(w, fmt.Sprintf("jobs[%d]: check type, payload, queue and numeric limits. To link jobs, use a workflow. Nothing was submitted.", i))
			return
		}
		items[i] = queue.BatchItem{Submission: input.job(), Delay: input.Delay}
	}
	results, err := s.q.SubmitBatch(r.Context(), items, s.limit)
	if err != nil {
		dbError(w, err)
		return
	}
	code, created := http.StatusOK, 0
	out := make([]map[string]any, len(results))
	for i, result := range results {
		out[i] = summary(result.Job)
		out[i]["created"] = result.Created
		if result.Created {
			code, created = http.StatusCreated, created+1
		}
	}
	write(w, code, map[string]any{"jobs": out, "created": created})
}

func uuid(s string) bool {
	var u pgtype.UUID
	return len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-' && u.Scan(s) == nil
}
func (s server) job(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid(id) {
		bad(w, "Invalid job ID.")
		return
	}
	var j queue.Detail
	var err error
	switch r.Pattern {
	case "POST /v1/jobs/{id}/cancel":
		j, err = s.q.Cancel(r.Context(), id)
	case "POST /v1/jobs/{id}/retry":
		j, err = s.q.Retry(r.Context(), id, s.limit)
	default:
		j, err = s.q.Get(r.Context(), id)
	}
	if err != nil {
		dbError(w, err)
		return
	}
	write(w, 200, j)
}

func (s server) list(w http.ResponseWriter, r *http.Request) {
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		bad(w, "Invalid query.")
		return
	}
	for k, vals := range v {
		if len(vals) != 1 || vals[0] == "" || (k != "limit" && k != "cursor" && k != "type" && k != "status" && !searchField(k)) {
			bad(w, "Invalid query parameter.")
			return
		}
	}
	status, kind := v.Get("status"), v.Get("type")
	switch status {
	case "", "queued", "running", "succeeded", "dead", "cancelled":
	default:
		bad(w, "Invalid status.")
		return
	}
	if len(kind) > 128 || (kind != "" && strings.TrimSpace(kind) == "") {
		bad(w, "Invalid type.")
		return
	}
	limit, after, ok := page(w, v)
	if !ok {
		return
	}
	filter, ok := parseFilter(v)
	if !ok {
		bad(w, "Use exact UUIDs and increasing RFC3339 time bounds.")
		return
	}
	jobs, e := s.q.Search(r.Context(), status, kind, after, limit+1, filter)
	if e != nil {
		dbError(w, e)
		return
	}
	var next *string
	if len(jobs) > limit {
		jobs = jobs[:limit]
		last := jobs[limit-1]
		v := encodeCursor(last.Created, last.ID)
		next = &v
	}
	write(w, 200, map[string]any{"jobs": jobs, "next_cursor": next})
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err != nil {
		var size *http.MaxBytesError
		if errors.As(err, &size) {
			problem(w, 413, "BODY_TOO_LARGE", "Request exceeds 1 MiB.")
		} else {
			bad(w, "Cannot read request.")
		}
		return nil, false
	}
	return data, true
}

func page(w http.ResponseWriter, v url.Values) (int, *queue.Cursor, bool) {
	var err error
	limit := 25
	if v.Has("limit") {
		limit, err = strconv.Atoi(v.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			bad(w, "Limit must be 1 through 100.")
			return 0, nil, false
		}
	}
	var after *queue.Cursor
	if token := v.Get("cursor"); token != "" {
		data, e := base64.RawURLEncoding.DecodeString(token)
		stamp, id, found := strings.Cut(string(data), "|")
		at, te := time.Parse(time.RFC3339Nano, stamp)
		if e != nil || te != nil || !found || !uuid(id) {
			bad(w, "Invalid cursor.")
			return 0, nil, false
		}
		after = &queue.Cursor{Created: at, ID: id}
	}
	return limit, after, true
}
func encodeCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}
func (s server) createSchedule(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r)
	if !ok {
		return
	}
	in := scheduler.Input{Queue: "default"}
	if !decodeFields(data, map[string]any{"queue": &in.Queue, "name": &in.Name, "cron": &in.Cron, "type": &in.Kind, "payload": &in.Payload}) || !queue.ValidRoute(in.Queue) || !s.allowedKind(in.Kind) {
		bad(w, "Invalid schedule submission.")
		return
	}
	v, err := s.schedules.Create(r.Context(), in)
	if err != nil {
		dbError(w, err)
		return
	}
	w.Header().Set("Location", "/v1/schedules/"+v.ID)
	write(w, 201, v)
}
func (s server) schedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid(id) {
		bad(w, "Invalid schedule ID.")
		return
	}
	var v scheduler.Schedule
	var err error
	if r.Method == http.MethodPost {
		v, err = s.schedules.Change(r.Context(), id, "", true)
	} else if r.Method == http.MethodPatch {
		data, ok := readBody(w, r)
		if !ok {
			return
		}
		var cron string
		if !decodeFields(data, map[string]any{"cron": &cron}) || cron == "" {
			bad(w, "Supply one five-field UTC cron expression.")
			return
		}
		v, err = s.schedules.Change(r.Context(), id, cron, false)
	} else if r.Method == http.MethodDelete {
		v, err = s.schedules.Disable(r.Context(), id)
	} else {
		v, err = s.schedules.Get(r.Context(), id)
	}
	if err != nil {
		dbError(w, err)
		return
	}
	write(w, 200, v)
}
func (s server) listSchedules(w http.ResponseWriter, r *http.Request) {
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		bad(w, "Invalid query.")
		return
	}
	for key, values := range v {
		if len(values) != 1 || values[0] == "" || (key != "limit" && key != "cursor") {
			bad(w, "Invalid query parameter.")
			return
		}
	}
	limit, after, ok := page(w, v)
	if !ok {
		return
	}
	rows, err := s.schedules.List(r.Context(), after, limit+1)
	if err != nil {
		dbError(w, err)
		return
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		token := encodeCursor(last.Created, last.ID)
		next = &token
	}
	write(w, 200, map[string]any{"schedules": rows, "next_cursor": next})
}
