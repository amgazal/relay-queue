package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/amgazal/relay-queue/internal/application"
	"github.com/amgazal/relay-queue/internal/queue"
)

func searchField(k string) bool {
	switch k {
	case "id", "schedule_id", "created_from", "created_to", "scheduled_from", "scheduled_to":
		return true
	}
	return false
}
func parseFilter(v url.Values) (queue.Filter, bool) {
	var f queue.Filter
	for key, dest := range map[string]**string{"id": &f.ID, "schedule_id": &f.Schedule} {
		if raw := v.Get(key); raw != "" {
			if !uuid(raw) {
				return f, false
			}
			*dest = &raw
		}
	}
	for key, dest := range map[string]**time.Time{"created_from": &f.CreatedFrom, "created_to": &f.CreatedTo, "scheduled_from": &f.ScheduledFrom, "scheduled_to": &f.ScheduledTo} {
		if raw := v.Get(key); raw != "" {
			at, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return f, false
			}
			*dest = &at
		}
	}
	return f, (f.CreatedFrom == nil || f.CreatedTo == nil || f.CreatedFrom.Before(*f.CreatedTo)) && (f.ScheduledFrom == nil || f.ScheduledTo == nil || f.ScheduledFrom.Before(*f.ScheduledTo))
}

// Every tenant query binds the authenticated owner. Never accept an owner from the URL.
func (s server) snapshot(w http.ResponseWriter, r *http.Request, sql string, args ...any) {
	var data json.RawMessage
	if err := s.pool.QueryRow(r.Context(), sql, args...).Scan(&data); err != nil {
		dbError(w, err)
		return
	}
	if len(data) == 0 {
		dbError(w, queue.ErrMissing)
		return
	}
	write(w, 200, data)
}

func (s server) attempts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid(id) {
		bad(w, "Invalid job ID.")
		return
	}
	before := int64(2147483648)
	if raw := r.URL.Query().Get("before"); raw != "" {
		n, e := strconv.ParseInt(raw, 10, 32)
		if e != nil || n < 1 {
			bad(w, "Use a positive attempt number.")
			return
		}
		before = n
	}
	s.snapshot(w, r, `SELECT (SELECT jsonb_build_object(
 'application_id',j.application_id,'created_at',j.created_at,'cancelled_at',CASE WHEN j.state='cancelled' THEN j.updated_at END,
 'payload',jsonb_build_object('shape',jsonb_typeof(j.payload),'bytes',octet_length(j.payload::text),
 'event_id',CASE WHEN kind='webhook.deliver' AND payload->>'event_id' ~ '^[0-9a-f-]{36}$' THEN payload->>'event_id' END,
 'duration',CASE WHEN kind='demo.wait' AND payload->>'duration' ~ '^[0-9.msuh]{1,16}$' THEN payload->>'duration' END),
 'attempts',coalesce((SELECT jsonb_agg(a ORDER BY number DESC) FROM
 (SELECT attempt_number AS number,started_at,finished_at,outcome,
 round(extract(epoch FROM finished_at-started_at)*1000,2) AS duration_ms,
 CASE WHEN error_message ~ '^(permanent failure: )?webhook HTTP [0-9]{3}$'
 OR error_message IN ('handler panic','intentional demonstration failure','context deadline exceeded','webhook transport failure','permanent failure: invalid webhook event','permanent failure: unknown webhook destination') THEN error_message
 WHEN error_message IS NOT NULL THEN 'Handler failed (details withheld)' END AS failure
 FROM job_attempts WHERE job_id=j.id AND attempt_number<$3::bigint ORDER BY attempt_number DESC LIMIT 50) a),'[]'::jsonb)
 ) FROM jobs j WHERE id=$1 AND application_id=$2)`, id, application.ID(r.Context()), before)
}

func (s server) overview(w http.ResponseWriter, r *http.Request) {
	minutes := 60
	switch r.URL.Query().Get("range") {
	case "", "1h":
	case "24h":
		minutes = 1440
	case "7d":
		minutes = 10080
	default:
		bad(w, "Choose 1h, 24h or 7d.")
		return
	}
	s.snapshot(w, r, `WITH bounds AS NOT MATERIALIZED (SELECT now()-$2::integer*interval '1 minute' AS since, $2::integer*interval '5 seconds' AS step),
 activity AS (SELECT started_at,finished_at,outcome,attempt_number,
 CASE WHEN attempt_number=1 THEN greatest(0,extract(epoch FROM started_at-greatest(coalesce(j.requested_at,j.created_at+j.delay_seconds*interval '1 second'),j.released_at,CASE WHEN j.predecessor_id IS NOT NULL THEN (SELECT p.completed_at FROM jobs p WHERE p.id=j.predecessor_id AND p.application_id=j.application_id) END)))*1000 END AS wait_ms
 FROM job_attempts a JOIN jobs j ON j.id=a.job_id CROSS JOIN bounds
 WHERE j.application_id=$1 AND a.started_at>=since)
 SELECT jsonb_build_object('application_id',id,'name',name,'limit',submissions_per_minute,
 'max_concurrent',max_concurrent,'max_priority',max_priority,'allowed_queues',allowed_queues,
 'active',(SELECT count(*) FROM jobs WHERE application_id=applications.id AND state='running'),
 'eligible',(SELECT count(*) FROM jobs WHERE application_id=applications.id AND state='queued' AND unmet=0 AND available_at<=now() AND (predecessor_id IS NULL OR (SELECT p.state='succeeded' FROM jobs p WHERE p.id=jobs.predecessor_id AND p.application_id=jobs.application_id)) AND priority<=max_priority AND (cardinality(allowed_queues)=0 OR queue_name=ANY(allowed_queues))),'as_of',now(),
 'schedules',(SELECT count(*) FROM schedules WHERE enabled AND application_id=$1),
 'queues',(SELECT coalesce(jsonb_agg(q),'[]') FROM (SELECT queue_name AS name,count(*) FILTER(WHERE state='queued') AS pending,count(*) FILTER(WHERE state='running') AS running FROM jobs WHERE application_id=$1 AND state IN ('queued','running') GROUP BY queue_name ORDER BY pending DESC,queue_name LIMIT 50) q),
 'activity',(SELECT jsonb_build_object('attempts',count(*),
 'queue_percentiles',percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY wait_ms),
 'execution_percentiles',percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY extract(epoch FROM finished_at-started_at)*1000),
 'failed',count(*) FILTER(WHERE outcome='failed'),'expired',count(*) FILTER(WHERE outcome='expired'),
 'retries',count(*) FILTER(WHERE attempt_number>1),'queue_ms',avg(wait_ms),'execution_ms',avg(extract(epoch FROM finished_at-started_at)*1000)) FROM activity),
 'buckets',(SELECT jsonb_agg(jsonb_build_object('start',since+i*step,'completed',coalesce(n,0)) ORDER BY i)
 FROM bounds CROSS JOIN generate_series(0,11) i LEFT JOIN
 (SELECT floor(extract(epoch FROM completed_at-since)/extract(epoch FROM step)) AS slot,count(*) AS n FROM jobs CROSS JOIN bounds
 WHERE application_id=$1 AND completed_at>=since AND completed_at<now() GROUP BY 1) c ON slot=i))
 FROM applications WHERE id=$1`, application.ID(r.Context()), minutes)
}

// Read-only fleet aggregates. The observer credential cannot impersonate an application.
func (s server) authorizeObserver(w http.ResponseWriter, r *http.Request) bool {
	got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	want := sha256.Sum256([]byte("Bearer " + s.policy.Observer))
	if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		problem(w, 401, "UNAUTHORIZED", "Observer credential required.")
		return false
	}
	return true
}
func (s server) observer(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeObserver(w, r) {
		return
	}
	s.snapshot(w, r, `SELECT jsonb_build_object('workers',coalesce((SELECT jsonb_agg(w ORDER BY w."lastSeen" DESC) FROM (
 SELECT instance AS id,worker,version,capacity AS concurrency,active,last_seen AS "lastSeen",
 CASE WHEN status='stopped' THEN status WHEN last_seen<now()-interval '6 seconds' THEN 'stale' ELSE status END AS state
 FROM worker_instances WHERE last_seen>now()-interval '24 hours') w),'[]'),'applications',coalesce(jsonb_agg(x),'[]')) FROM (
 SELECT id,name,status,submissions_per_minute,max_concurrent,max_priority,allowed_queues,
 (SELECT count(*) FROM application_keys WHERE application_id=a.id AND revoked_at IS NULL) AS active_keys,
 (SELECT count(*) FROM schedules WHERE application_id=a.id AND enabled) AS schedules,
 (SELECT count(*) FROM jobs WHERE application_id=a.id) AS total,
 (SELECT count(*) FROM jobs WHERE application_id=a.id AND state='queued') AS queued,
 (SELECT count(*) FROM jobs WHERE application_id=a.id AND state='running') AS running
 FROM applications a ORDER BY created_at DESC,id LIMIT 100) x`)
}
