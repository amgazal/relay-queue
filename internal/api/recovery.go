package api

import (
	"net/http"
	"strconv"

	"github.com/amgazal/relay-queue/internal/application"
)

// Walk only through queued links. A cancelled intermediate is itself a
// blocker even if its ancestor later succeeds. Depth strictly decreases.
func (s server) recovery(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	reason, after, blocker := q.Get("reason"), q.Get("after"), q.Get("blocker")
	for key, values := range q {
		if len(values) != 1 || (key != "reason" && key != "after" && key != "blocker") {
			bad(w, "Unknown or repeated recovery filter.")
			return
		}
	}
	if (reason != "" && reason != "dead" && reason != "cancelled" && reason != "waiting") || (after != "" && !uuid(after)) || (blocker != "" && !uuid(blocker)) {
		bad(w, "Use waiting, dead or cancelled and valid job IDs.")
		return
	}
	s.snapshot(w, r, `WITH RECURSIVE held AS MATERIALIZED (
 SELECT j.id,j.predecessor_id,j.created_at,p.state,p.predecessor_id AS prior,p.attempt_count,p.dependency_depth
 FROM jobs j JOIN jobs p ON p.id=j.predecessor_id AND p.application_id=$1
 WHERE j.application_id=$1 AND j.state='queued' AND j.predecessor_id IS NOT NULL AND p.state<>'succeeded'
 ), walk AS (
 SELECT id,predecessor_id,created_at,predecessor_id AS blocker,state,prior,attempt_count,dependency_depth FROM held
 UNION ALL
 SELECT w.id,w.predecessor_id,w.created_at,p.id,p.state,p.predecessor_id,p.attempt_count,p.dependency_depth
 FROM walk w JOIN jobs p ON p.id=w.prior AND p.application_id=$1 AND p.dependency_depth<w.dependency_depth
 WHERE w.state='queued' AND p.state<>'succeeded'
 ), resolved AS (
 SELECT DISTINCT ON (id) id,predecessor_id,blocker,state AS blocker_status,attempt_count,
 floor(greatest(0,extract(epoch FROM now()-created_at)))::bigint AS age_seconds,
 CASE WHEN state IN ('dead','cancelled') THEN state ELSE 'waiting' END AS reason
 FROM walk ORDER BY id,dependency_depth
 ), filtered AS (
 SELECT *,count(*) OVER(PARTITION BY blocker) AS affected FROM resolved
 WHERE ($2='' OR reason=$2) AND (nullif($3,'')::uuid IS NULL OR blocker=nullif($3,'')::uuid)
 ), page AS (SELECT * FROM filtered WHERE id>=$4::uuid ORDER BY id LIMIT 26)
 SELECT jsonb_build_object('application_id',$1::uuid,'as_of',now(),'total',(SELECT count(*) FROM filtered),
 'oldest_seconds',coalesce((SELECT max(age_seconds) FROM filtered),0),
 'jobs',coalesce((SELECT jsonb_agg(x ORDER BY id) FROM (SELECT * FROM page ORDER BY id LIMIT 25) x),'[]'),
 'next_cursor',(SELECT id FROM page ORDER BY id OFFSET 25 LIMIT 1))`, application.ID(r.Context()), reason, blocker, cursorFloor(after))
}

// Fleet aggregates only. Payload size is an upper estimate of candidate
// bytes, never permission to remove replay material.
func (s server) retention(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeObserver(w, r) {
		return
	}
	days := 30
	q := r.URL.Query()
	if len(q) > 0 {
		n, err := strconv.Atoi(q.Get("days"))
		if err != nil || n < 1 || n > 36500 || len(q) != 1 || len(q["days"]) != 1 {
			bad(w, "Use days between 1 and 36500.")
			return
		}
		days = n
	}
	s.snapshot(w, r, `WITH bounds AS (SELECT now()-make_interval(days=>$1) AS cutoff),
 grouped AS (
 SELECT state,count(*) AS records,min(updated_at) AS oldest,
 count(*) FILTER(WHERE updated_at<cutoff) AS aged,
 count(*) FILTER(WHERE state='succeeded' AND updated_at<cutoff AND NOT active) AS candidates,
 coalesce(sum(pg_column_size(payload)) FILTER(WHERE state='succeeded' AND updated_at<cutoff AND NOT active),0) AS estimated_bytes,
 count(*) FILTER(WHERE active) AS active_parents
 FROM jobs j CROSS JOIN bounds LEFT JOIN
 (SELECT predecessor_id,true AS linked FROM jobs WHERE predecessor_id IS NOT NULL AND state IN ('queued','running')
 UNION SELECT e.parent_id,true FROM workflow_edges e JOIN jobs k ON k.id=e.child_id WHERE k.state IN ('queued','running')) c ON c.predecessor_id=j.id
 CROSS JOIN LATERAL (SELECT coalesce(c.linked,false) AS active) flags GROUP BY state
 )
 SELECT jsonb_build_object('days',$1::integer,'as_of',now(),'database_bytes',pg_database_size(current_database()),
 'states',coalesce((SELECT jsonb_agg(g ORDER BY state) FROM grouped g),'[]'),
 'attempts_bytes',pg_total_relation_size('job_attempts'),'audit_bytes',pg_total_relation_size('management_events'),
 'workers_bytes',pg_total_relation_size('worker_instances'))`, days)
}
