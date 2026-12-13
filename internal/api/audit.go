package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/amgazal/relay-queue/internal/application"
)

func (s server) audit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	owner := application.ID(r.Context())
	if r.URL.Path == "/observer/audit" {
		if !s.authorizeObserver(w, r) {
			return
		}
		owner = q.Get("application_id")
		if owner != "" && !uuid(owner) {
			bad(w, "Invalid application ID.")
			return
		}
	} else if q.Has("application_id") {
		bad(w, "Application scope is fixed.")
		return
	}
	resource := q.Get("resource_id")
	if resource != "" && !uuid(resource) {
		bad(w, "Invalid resource UUID.")
		return
	}
	before := int64(1<<63 - 1)
	if q.Has("before") {
		n, e := strconv.ParseInt(q.Get("before"), 10, 64)
		if e != nil || n < 1 {
			bad(w, "Use the previous page's next cursor.")
			return
		}
		before = n
	}
	var from, to *time.Time
	for key, dest := range map[string]**time.Time{"from": &from, "to": &to} {
		if q.Has(key) {
			at, e := time.Parse(time.RFC3339Nano, q.Get(key))
			if e != nil {
				bad(w, "Use RFC3339 timestamps.")
				return
			}
			*dest = &at
		}
	}
	if from != nil && to != nil && !from.Before(*to) {
		bad(w, "End must follow start.")
		return
	}
	s.snapshot(w, r, `WITH matches AS (
 SELECT * FROM management_events WHERE ($1='' OR application_id=nullif($1,'')::uuid)
 AND ($2='' OR action=$2) AND ($3='' OR resource_id=nullif($3,'')::uuid)
 AND ($4::timestamptz IS NULL OR occurred_at>=$4) AND ($5::timestamptz IS NULL OR occurred_at<$5)
 AND id<$6 ORDER BY id DESC LIMIT 26),
 page AS (SELECT * FROM matches ORDER BY id DESC LIMIT 25)
 SELECT jsonb_build_object('events',coalesce(jsonb_agg(to_jsonb(page)||jsonb_build_object('id',id::text) ORDER BY id DESC),'[]'),
 'next_cursor',CASE WHEN (SELECT count(*) FROM matches)>25 THEN min(id)::text END) FROM page`,
		owner, q.Get("action"), resource, from, to, before)
}
