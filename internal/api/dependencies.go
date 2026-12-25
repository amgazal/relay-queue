package api

import (
	"github.com/amgazal/relay-queue/internal/application"
	"net/http"
)

// One statement snapshots a bounded lineage and one page of direct children.
// Never include payload, key, handler errors or lease tokens in the graph.
func (s server) dependencies(w http.ResponseWriter, r *http.Request) {
	id, after := r.PathValue("id"), r.URL.Query().Get("after")
	if !uuid(id) || after != "" && !uuid(after) {
		bad(w, "Use job UUIDs for id and after.")
		return
	}
	s.snapshot(w, r, `WITH RECURSIVE lineage AS (
 SELECT id,predecessor_id,dependency_depth FROM jobs WHERE id=$1 AND application_id=$2
 UNION ALL
 SELECT p.id,p.predecessor_id,p.dependency_depth FROM jobs p JOIN lineage c
 ON p.id=c.predecessor_id AND p.dependency_depth<c.dependency_depth WHERE p.application_id=$2
 ), children AS (
 SELECT id FROM jobs WHERE application_id=$2 AND predecessor_id=$1 AND id>=$3::uuid ORDER BY id LIMIT 26
 ), nodes AS (
 SELECT j.id,j.predecessor_id,j.kind AS type,j.state AS status,j.dependency_depth AS depth,
 j.attempt_count,j.available_at AS scheduled_at,j.completed_at,
 CASE WHEN j.state<>'queued' THEN j.state
 WHEN j.unmet>0 OR j.predecessor_id IS NOT NULL AND p.state<>'succeeded' THEN 'dependency'
 WHEN j.available_at>now() THEN 'scheduled'
 WHEN j.priority>a.max_priority OR (cardinality(a.allowed_queues)>0 AND NOT j.queue_name=ANY(a.allowed_queues)) THEN 'restricted'
 WHEN a.max_concurrent>0 AND (SELECT count(*) FROM jobs r WHERE r.application_id=$2 AND r.state='running')>=a.max_concurrent THEN 'capacity'
 ELSE 'eligible' END AS eligibility
 FROM jobs j JOIN applications a ON a.id=j.application_id
 LEFT JOIN jobs p ON p.id=j.predecessor_id AND p.application_id=$2
 WHERE j.application_id=$2 AND j.id IN (SELECT id FROM lineage UNION ALL SELECT id FROM children ORDER BY id)
 )
 SELECT (SELECT jsonb_build_object('lineage',(SELECT jsonb_agg(n ORDER BY depth) FROM nodes n JOIN lineage l USING(id)),
 'children',coalesce((SELECT jsonb_agg(n ORDER BY id) FROM nodes n WHERE id IN (SELECT id FROM children ORDER BY id LIMIT 25)),'[]'),
 'next_cursor',(SELECT id FROM children ORDER BY id OFFSET 25 LIMIT 1),'as_of',now())
 WHERE EXISTS(SELECT FROM lineage))`, id, application.ID(r.Context()), cursorFloor(after))
}

func cursorFloor(after string) string {
	if after == "" {
		return application.Legacy
	}
	return after
}
