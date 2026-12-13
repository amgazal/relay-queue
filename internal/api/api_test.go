package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/amgazal/relay-queue/internal/metrics"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amgazal/relay-queue/internal/queue"
	"github.com/amgazal/relay-queue/internal/scheduler"
	"github.com/amgazal/relay-queue/internal/testdb"
	"github.com/amgazal/relay-queue/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
)

type fixture struct {
	*testing.T
	p *pgxpool.Pool
	s *httptest.Server
}

const credential = "test-credential"

func setup(t *testing.T, limit int) *fixture {
	p := testdb.Open(t)
	h, e := New(p, credential, limit, slog.New(slog.DiscardHandler))
	if e != nil {
		t.Fatal(e)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &fixture{t, p, s}
}

type reply struct {
	status int
	data   map[string]any
}

func (f *fixture) request(method, path, body, key string) (reply, error) {
	req, e := http.NewRequestWithContext(f.T.Context(), method, f.s.URL+path, strings.NewReader(body))
	if e != nil {
		return reply{}, e
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, e := f.s.Client().Do(req)
	if e != nil {
		return reply{}, e
	}
	defer res.Body.Close()
	var r reply
	r.status = res.StatusCode
	e = json.NewDecoder(res.Body).Decode(&r.data)
	if res.Header.Get("X-Request-ID") == "" {
		return r, errors.New("missing request ID")
	}
	if e == nil && r.status >= 400 {
		v, ok := r.data["error"].(map[string]any)
		if !ok || v["code"] == nil || v["message"] == nil {
			return r, errors.New("invalid error envelope")
		}
	}
	return r, e
}
func (f *fixture) call(method, path, body string, status int) map[string]any {
	f.Helper()
	r, e := f.request(method, path, body, credential)
	if e != nil || r.status != status {
		f.Fatalf("%s %s: %v %+v", method, path, e, r)
	}
	return r.data
}
func TestValidation(t *testing.T) {
	for _, s := range []string{`{}`, `{"type":"x"}`, `{"type":"","payload":1}`, `{"type":"x","payload":1,"new":1}`, `{"type":"x","payload":1,"max_attempts":0}`, `{"type":"x","type":"y","payload":1}`, `{"type":"x","payload":null}{}`} {
		if _, ok := decode([]byte(s)); ok {
			t.Fatal(s)
		}
	}
}
func TestHTTP(t *testing.T) {
	f := setup(t, 0)
	for _, key := range []string{"", "wrong"} {
		r, e := f.request("GET", "/v1/jobs", "", key)
		if e != nil || r.status != 401 {
			t.Fatal(r, e)
		}
	}
	f.call("GET", "/readyz", "", 200)
	f.call("POST", "/v1/jobs", "{", 400)
	f.call("POST", "/v1/jobs", strings.Repeat(" ", bodyLimit+1), 413)
	f.call("GET", "/v1/jobs/nope", "", 400)
	f.call("GET", "/v1/jobs/00000000-0000-0000-0000-000000000001", "", 404)
	for _, query := range []string{"limit=0", "limit=101", "cursor=!", "status=bad", "limit=1&limit=2"} {
		f.call("GET", "/v1/jobs?"+query, "", 400)
	}
	stats := f.call("GET", "/v1/stats", "", 200)
	if stats["oldest_queued_age_seconds"] != nil {
		t.Fatal(stats)
	}
	ids := map[string]bool{}
	for range 4 {
		id := f.call("POST", "/v1/jobs", `{"type":"echo","payload":null}`, 201)["id"].(string)
		ids[id] = true
	}
	f.call("POST", "/v1/jobs", `{"type":"other","payload":{}}`, 201)
	_, e := f.p.Exec(t.Context(), "UPDATE jobs SET created_at='2026-01-01'")
	if e != nil {
		t.Fatal(e)
	}
	path := "/v1/jobs?status=queued&type=echo&limit=2"
	for range 2 {
		data := f.call("GET", path, "", 200)
		rows := data["jobs"].([]any)
		if len(rows) != 2 {
			t.Fatal(data)
		}
		for _, row := range rows {
			id := row.(map[string]any)["id"].(string)
			if !ids[id] {
				t.Fatal(id)
			}
			delete(ids, id)
		}
		if cursor, ok := data["next_cursor"].(string); ok {
			path = "/v1/jobs?status=queued&type=echo&limit=2&cursor=" + cursor
		}
	}
	if len(ids) != 0 {
		t.Fatal(ids)
	}
	f.p.Close()
	f.call("GET", "/readyz", "", 503)
	r, e := f.request("GET", "/healthz", "", "")
	if e != nil || r.status != 200 {
		t.Fatal(e, r)
	}
}
func TestAdmissionAndReplay(t *testing.T) {
	f := setup(t, 2)
	body := `{"type":"delay","payload":1,"delay_seconds":10,"idempotency_key":"one"}`
	concurrent := func(same bool) map[int]int {
		ch := make(chan reply, 20)
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Go(func() {
				b := body
				if !same {
					b = fmt.Sprintf(`{"type":"extra","payload":%d}`, i)
				}
				r, e := f.request("POST", "/v1/jobs", b, credential)
				if e != nil {
					t.Error(e)
				}
				ch <- r
			})
		}
		wg.Wait()
		close(ch)
		counts := map[int]int{}
		for r := range ch {
			counts[r.status]++
		}
		return counts
	}
	if c := concurrent(true); c[201] != 1 || c[200] != 19 {
		t.Fatal(c)
	}
	if c := concurrent(false); c[201] != 1 || c[429] != 19 {
		t.Fatal(c)
	}
	id := f.call("POST", "/v1/jobs", body, 200)["id"].(string)
	f.call("POST", "/v1/jobs", strings.Replace(body, "10", "11", 1), 409)
	path := "/v1/jobs/" + id
	f.call("POST", path+"/retry", "", 409)
	f.call("POST", path+"/cancel", "", 200)
	f.call("POST", path+"/cancel", "", 409)
	if f.call("GET", path, "", 200)["status"] != "cancelled" {
		t.Fatal(id)
	}
}

func TestHTTPWithTwoWorkers(t *testing.T) {
	f := setup(t, 0)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	defer closeIfOpen(release)
	h := worker.Registry{"ok": func(ctx context.Context, _ json.RawMessage) error {
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, "fail": func(context.Context, json.RawMessage) error { return errors.New("demo failure") }}
	for i := range 2 {
		p, e := pgxpool.NewWithConfig(ctx, f.p.Config())
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(p.Close)
		w, e := worker.New(queue.New(p), worker.Config{ID: fmt.Sprint(i), Concurrency: 1, Lease: 10 * time.Second, Poll: 10 * time.Millisecond, Reap: time.Second, Timeout: time.Minute, Grace: time.Second}, h, slog.New(slog.DiscardHandler))
		if e != nil {
			t.Fatal(e)
		}
		wg.Go(func() { w.Run(ctx) })
	}
	var ids []string
	for range 2 {
		ids = append(ids, f.call("POST", "/v1/jobs", `{"type":"ok","payload":{}}`, 201)["id"].(string))
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("workers did not start")
		}
	}
	f.call("POST", "/v1/jobs/"+ids[0]+"/cancel", "", 409)
	close(release)
	body := `{"type":"fail","payload":1,"max_attempts":1,"idempotency_key":"test"}`
	fail := f.call("POST", "/v1/jobs", body, 201)["id"].(string)
	wait := func(id, status string, attempt int) {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			r := f.call("GET", "/v1/jobs/"+id, "", 200)
			if r["status"] == status && r["attempt_count"] == float64(attempt) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal(id, status)
	}
	for _, id := range ids {
		wait(id, "succeeded", 1)
	}
	wait(fail, "dead", 1)
	f.call("POST", "/v1/jobs/"+fail+"/retry", "", 200)
	wait(fail, "dead", 2)
	f.call("POST", "/v1/jobs", body, 200)
	data := f.call("GET", "/v1/stats", "", 200)
	if data["dead"] != float64(1) || data["completions_last_60s"] != float64(2) {
		t.Fatal(data)
	}
	var good bool
	e := f.p.QueryRow(ctx, "SELECT count(*)=4 AND count(DISTINCT worker_id)=2 AND count(*) FILTER(WHERE outcome='failed')=2 FROM job_attempts").Scan(&good)
	if e != nil || !good {
		t.Fatal(e, good)
	}
}
func closeIfOpen(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func TestScheduleEndpoints(t *testing.T) {
	f := setup(t, 0)
	path := "/v1/schedules"
	body := `{"name":"minute","type":"demo.sleep","payload":null,"cron":"* * * * *"}`
	r, err := f.request("POST", path, body, "")
	if err != nil || r.status != 401 {
		t.Fatal(r, err)
	}
	for _, invalid := range []string{strings.Replace(body, "* * * * *", "@daily", 1), strings.Replace(body, "demo.sleep", " ", 1), strings.Replace(body, "payload", "extra", 1)} {
		f.call("POST", path, invalid, 400)
	}
	id := f.call("POST", path, body, 201)["id"].(string)
	f.call("POST", path, body, 201)
	page := f.call("GET", path+"?limit=1", "", 200)
	last := f.call("GET", path+"?limit=1&cursor="+page["next_cursor"].(string), "", 200)
	if last["next_cursor"] != nil || len(last["schedules"].([]any)) != 1 {
		t.Fatal(last)
	}
	f.call("GET", path+"/"+id, "", 200)
	for range 2 {
		data := f.call("DELETE", path+"/"+id, "", 200)
		if data["enabled"] != false {
			t.Fatal(data)
		}
	}
	f.call("GET", path+"/00000000-0000-0000-0000-000000000000", "", 404)
}

func TestApplicationBoundaries(t *testing.T) {
	f := setup(t, 0)
	app := func(name string) string {
		var id string
		if err := f.p.QueryRow(t.Context(), "INSERT INTO applications(name) VALUES($1) RETURNING id::text", name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	issue := func(id, key string) {
		digest := sha256.Sum256([]byte(key))
		if _, err := f.p.Exec(t.Context(), "INSERT INTO application_keys(application_id,digest) VALUES($1,$2)", id, digest[:]); err != nil {
			t.Fatal(err)
		}
	}
	a, b := app("A"), app("B")
	issue(a, "first")
	issue(a, "rotated")
	issue(b, "second")
	call := func(key, method, path, body string, status int) map[string]any {
		t.Helper()
		r, e := f.request(method, path, body, key)
		if e != nil || r.status != status {
			t.Fatalf("%s %s: %v %+v", method, path, e, r)
		}
		return r.data
	}
	const body = `{"type":"demo.noop","queue":"mail","payload":{},"idempotency_key":"one"}`
	first := call("first", "POST", "/v1/jobs", body, 201)["id"].(string)
	second := call("second", "POST", "/v1/jobs", body, 201)["id"].(string)
	if first == second {
		t.Fatal("shared job")
	}
	call("rotated", "POST", "/v1/jobs", body, 200)
	call("rotated", "POST", "/v1/jobs", strings.Replace(body, "mail", "sms", 1), 409)
	call("second", "GET", "/v1/jobs/"+first, "", 404)
	for _, op := range []string{"cancel", "retry"} {
		call("second", "POST", "/v1/jobs/"+first+"/"+op, "", 404)
	}
	jobs := call("second", "GET", "/v1/jobs", "", 200)["jobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["id"] != second {
		t.Fatal(jobs)
	}
	schedule := call("first", "POST", "/v1/schedules", `{"queue":"mail","name":"weekly","type":"demo.noop","cron":"0 0 * * 1","payload":{}}`, 201)["id"].(string)
	call("second", "DELETE", "/v1/schedules/"+schedule, "", 404)
	call("second", "GET", "/v1/schedules/"+schedule, "", 404)
	schedules := call("second", "GET", "/v1/schedules", "", 200)["schedules"].([]any)
	if len(schedules) != 0 {
		t.Fatal(schedules)
	}
	call("second", "POST", "/v1/applications", "{}", 404)
	events := call("first", "GET", "/v1/audit?resource_id="+schedule, "", 200)["events"].([]any)
	if len(events) != 1 || events[0].(map[string]any)["action"] != "schedule.create" || !uuid(events[0].(map[string]any)["actor"].(string)) {
		t.Fatal(events)
	}
	if len(call("second", "GET", "/v1/audit?resource_id="+schedule, "", 200)["events"].([]any)) != 0 {
		t.Fatal("foreign history")
	}
	call("second", "GET", "/v1/audit?application_id="+a, "", 400)
	if _, err := f.p.Exec(t.Context(), "UPDATE applications SET allowed_queues='{mail}',max_priority=0 WHERE id=$1", a); err != nil {
		t.Fatal(err)
	}
	call("first", "POST", "/v1/jobs", `{"type":"demo.sleep","payload":{}}`, 403)
	call("first", "POST", "/v1/jobs", `{"type":"demo.sleep","queue":"mail","priority":1,"payload":{}}`, 403)
	call("first", "POST", "/v1/schedules", `{"name":"daily","type":"demo.noop","payload":{},"cron":"0 0 * * *"}`, 403)
	call("first", "PATCH", "/v1/applications/"+a, `{"max_priority":1000}`, 404)
	digest := sha256.Sum256([]byte("first"))
	if _, err := f.p.Exec(t.Context(), "UPDATE application_keys SET revoked_at=now() WHERE digest=$1", digest[:]); err != nil {
		t.Fatal(err)
	}
	call("first", "GET", "/v1/jobs/"+first, "", 401)
	call("rotated", "GET", "/v1/jobs/"+first, "", 200)
	q := queue.New(f.p)
	claims, err := q.Claim(t.Context(), "default", 2, time.Minute)
	if err != nil || len(claims) != 0 {
		t.Fatal(claims, err)
	}
	q.Routes = []string{"mail"}
	claims, err = q.Claim(t.Context(), "mail", 2, time.Minute)
	if err != nil || len(claims) != 2 {
		t.Fatal(claims, err)
	}
	// Dispatch a real occurrence and inspect the committed ownership and route.
	if _, err := f.p.Exec(t.Context(), "UPDATE schedules SET next_run=now() WHERE id=$1", schedule); err != nil {
		t.Fatal(err)
	}
	dispatched, err := scheduler.New(f.p, 0).Dispatch(t.Context())
	if err != nil || !dispatched {
		t.Fatal(dispatched, err)
	}
	var occurrence string
	if err := f.p.QueryRow(t.Context(), "SELECT id::text FROM jobs WHERE schedule_id=$1 AND queue_name='mail' AND application_id=$2", schedule, a).Scan(&occurrence); err != nil {
		t.Fatal(err)
	}
	call("second", "GET", "/v1/jobs/"+occurrence, "", 404)
	call("rotated", "GET", "/v1/jobs/"+occurrence, "", 200)

	// Without a global capacity lock, the application unique index arbitrates races.
	responses := make(chan reply, 12)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			r, err := f.request("POST", "/v1/jobs", strings.Replace(body, "one", "concurrent", 1), "rotated")
			if err != nil {
				t.Error(err)
			}
			responses <- r
		})
	}
	wg.Wait()
	close(responses)
	counts := map[int]int{}
	for response := range responses {
		counts[response.status]++
	}
	if counts[201] != 1 || counts[200] != 11 {
		t.Fatal(counts)
	}
	if _, err := f.p.Exec(t.Context(), "UPDATE applications SET submissions_per_minute=1 WHERE id=$1", b); err != nil {
		t.Fatal(err)
	}
	call("second", "POST", "/v1/jobs", strings.Replace(body, "one", "two", 1), 429)
	call("second", "POST", "/v1/jobs", body, 200)
	if _, err := f.p.Exec(t.Context(), "UPDATE jobs SET created_at=created_at-interval '10 years' WHERE id=$1", second); err != nil {
		t.Fatal(err)
	}
	if replay := call("second", "POST", "/v1/jobs", body, 200); replay["id"] != second {
		t.Fatal("retained idempotency key returned a different job")
	}
	call("second", "POST", "/v1/jobs", strings.Replace(body, "one", "later", 1), 201)
}

func TestHostedPolicy(t *testing.T) {
	p := testdb.Open(t)
	h, err := WithPolicy(p, credential, 100, slog.New(slog.DiscardHandler), metrics.New(nil), Policy{MaxInFlight: 1, WebhooksOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	run := func(method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+credential)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res.Code
	}
	if run("POST", "/v1/jobs", `{"type":"demo.wait","payload":{}}`) != 400 || run("POST", "/v1/schedules", `{"type":"demo.sleep","name":"x","cron":"* * * * *","payload":{}}`) != 400 {
		t.Fatal("accepted demo workload")
	}
	if run("POST", "/v1/jobs", `{"type":"webhook.deliver","payload":{}}`) != 201 {
		t.Fatal("rejected hook")
	}
	if run("GET", "/metrics", "") != 404 {
		t.Fatal("public metrics")
	}
	// Simulate a slow body after authentication.
	reader, writer := io.Pipe()
	defer writer.Close()
	req := httptest.NewRequest("POST", "/v1/jobs", reader)
	req.Header.Set("Authorization", "Bearer "+credential)
	done := make(chan struct{})
	go func() { defer close(done); defer reader.Close(); h.ServeHTTP(httptest.NewRecorder(), req) }()
	if _, err := writer.Write([]byte("{")); err != nil {
		t.Fatal(err)
	}
	if run("GET", "/v1/jobs", "") != 503 || run("GET", "/healthz", "") != 200 {
		t.Fatal("saturation policy")
	}
	writer.Close()
	<-done
	if run("GET", "/v1/jobs", "") != 200 {
		t.Fatal("slot leak")
	}
}

func TestManagement(t *testing.T) {
	f := setup(t, 0)
	token := strings.Repeat("o", 32)
	h, e := WithPolicy(f.p, credential, 0, slog.New(slog.DiscardHandler), metrics.New(nil), Policy{Observer: token})
	if e != nil {
		t.Fatal(e)
	}
	f.s = httptest.NewServer(h)
	defer f.s.Close()
	other := sha256.Sum256([]byte("other"))
	_, e = f.p.Exec(t.Context(), "WITH a AS (INSERT INTO applications(name) VALUES ('second') RETURNING id) INSERT INTO application_keys(application_id,digest) SELECT id,$1 FROM a", other[:])
	if e != nil {
		t.Fatal(e)
	}
	post := `{"type":"demo.fail","payload":{"secret":"never-render"},"retry_initial_seconds":4,"retry_max_seconds":6,"idempotency_key":"a"}`
	j := f.call("POST", "/v1/jobs", post, 201)["id"].(string)
	f.call("POST", "/v1/jobs", post, 200)
	f.call("POST", "/v1/jobs", strings.Replace(post, "4", "5", 1), 409)
	f.call("POST", "/v1/jobs", strings.Replace(post, "4", "7", 1), 400)
	f.call("GET", "/v1/overview?range=7d", "", 200)
	f.call("GET", "/v1/overview?range=1y", "", 400)
	path := "/v1/jobs/" + j + "/attempts"
	if strings.Contains(fmt.Sprint(f.call("GET", path, "", 200)), "never-render") {
		t.Fatal("payload exposed")
	}
	if len(f.call("GET", "/v1/jobs?id="+j+"&created_from=2020-01-01T00:00:00Z", "", 200)["jobs"].([]any)) != 1 {
		t.Fatal("filter")
	}
	f.call("GET", "/v1/jobs?scheduled_to=bad", "", 400)
	sid := f.call("POST", "/v1/schedules", `{"name":"daily","cron":"0 0 * * *","type":"demo.noop","payload":{}}`, 201)["id"].(string)
	schedule := "/v1/schedules/" + sid
	f.call("DELETE", schedule, "", 200)
	f.call("PATCH", schedule, `{"cron":"1 1 * * *"}`, 200)
	for _, tc := range []struct {
		method, url, body, key string
		code                   int
	}{
		{"GET", "/observer/retention", "", credential, 401}, {"GET", "/observer/retention", "", token, 200},
		{"GET", "/observer/retention?days=0", "", token, 400}, {"GET", "/v1/recovery", "", token, 401},
		{"GET", "/observer/audit", "", credential, 401}, {"GET", "/observer/audit", "", token, 200}, {"GET", "/v1/audit", "", token, 401},
		{"GET", "/observer", "", "", 401}, {"GET", "/observer", "", credential, 401}, {"GET", "/observer", "", token, 200},
		{"GET", "/v1/overview", "", token, 401}, {"GET", "/v1/overview", "", "", 401},
		{"GET", path, "", "", 401}, {"GET", path, "", "other", 404},
		{"POST", schedule + "/resume", "", "", 401}, {"POST", schedule + "/resume", "", "other", 404},
		{"PATCH", schedule, `{"cron":"* * * * *"}`, "", 401}, {"PATCH", schedule, `{"cron":"* * * * *"}`, "other", 404},
	} {
		r, e := f.request(tc.method, tc.url, tc.body, tc.key)
		if e != nil || r.status != tc.code {
			t.Fatalf("%s %d %v", tc.url, r.status, e)
		}
	}
	f.call("POST", schedule+"/resume", "", 200)
}

func TestAuditRollbackAndPages(t *testing.T) {
	f := setup(t, 0)
	ctx := t.Context()
	id := f.call("POST", "/v1/jobs", `{"type":"demo.sleep","payload":{"private":"redacted-test"}}`, 201)["id"].(string)
	if _, e := f.p.Exec(ctx, "ALTER TABLE management_events ADD CONSTRAINT fail_test CHECK (action <> 'job.cancel')"); e != nil {
		t.Fatal(e)
	}
	result, _ := f.request("POST", "/v1/jobs/"+id+"/cancel", "", credential)
	if result.status < 500 || f.call("GET", "/v1/jobs/"+id, "", 200)["status"] != "queued" {
		t.Fatal("cancel escaped audit failure")
	}
	if _, e := f.p.Exec(ctx, "ALTER TABLE management_events DROP CONSTRAINT fail_test"); e != nil {
		t.Fatal(e)
	}
	f.call("POST", "/v1/jobs/"+id+"/cancel", "", 200)
	if _, e := f.p.Exec(ctx, `INSERT INTO schedules(name,cron,kind,payload,next_run)
 SELECT 'private','0 0 * * *','demo.noop','{}',now() FROM generate_series(1,26)`); e != nil {
		t.Fatal(e)
	}
	page := f.call("GET", "/v1/audit?action=schedule.create", "", 200)
	next := f.call("GET", "/v1/audit?action=schedule.create&before="+page["next_cursor"].(string), "", 200)
	if len(page["events"].([]any)) != 25 || len(next["events"].([]any)) != 1 || next["next_cursor"] != nil {
		t.Fatal("invalid pagination")
	}
	events := f.call("GET", "/v1/audit?resource_id="+id, "", 200)["events"].([]any)
	if len(events) != 1 || strings.Contains(fmt.Sprint(events), "redacted-test") {
		t.Fatal("invalid audit projection")
	}
	for _, path := range []string{"?before=0", "?resource_id=foo", "?from=invalid", "?from=2030-01-01T00:00:00Z&to=2000-01-01T00:00:00Z"} {
		f.call("GET", "/v1/audit"+path, "", 400)
	}
	f.call("DELETE", "/v1/audit", "", 404)
}

func TestDependencyContract(t *testing.T) {
	f := setup(t, 0)
	jobs := "/v1/jobs"
	parent := f.call("POST", jobs, `{"type":"demo.sleep","payload":{},"delay_seconds":60}`, 201)["id"].(string)
	body := fmt.Sprintf(`{"type":"demo.sleep","payload":{},"idempotency_key":"child","predecessor_id":"%s"}`, parent)
	child := f.call("POST", jobs, body, 201)["id"].(string)
	if f.call("POST", jobs, body, 200)["id"] != child {
		t.Fatal("replay")
	}
	f.call("POST", jobs, strings.Replace(body, parent, child, 1), 409)
	f.call("POST", jobs, strings.Replace(body, parent, "bad", 1), 400)
	var foreign string
	if err := f.p.QueryRow(t.Context(), `WITH a AS (INSERT INTO applications(name) VALUES('elsewhere') RETURNING id)
 INSERT INTO jobs(application_id,kind,payload) SELECT id,'x','{}' FROM a RETURNING id`).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	f.call("POST", jobs, strings.Replace(body, parent, foreign, 1), 404)
	f.call("GET", jobs+"/"+foreign+"/dependencies", "", 404)
	f.call("POST", jobs+"/"+parent+"/cancel", "", 200)
	path := f.call("GET", jobs+"/"+child+"/dependencies", "", 200)["lineage"].([]any)
	if len(path) != 2 || path[0].(map[string]any)["status"] != "cancelled" || path[1].(map[string]any)["eligibility"] != "dependency" {
		t.Fatal(path)
	}
	if len(f.call("GET", "/v1/audit?action=job.link", "", 200)["events"].([]any)) != 1 {
		t.Fatal("audit")
	}
	for i := 0; i < 26; i++ {
		f.call("POST", jobs, strings.Replace(body, "child", fmt.Sprint(i), 1), 201)
	}
	url := jobs + "/" + parent + "/dependencies"
	page := f.call("GET", url, "", 200)
	if len(page["children"].([]any)) != 25 || len(f.call("GET", url+"?after="+page["next_cursor"].(string), "", 200)["children"].([]any)) != 2 {
		t.Fatal("pagination")
	}
}

func TestRecoveryInventory(t *testing.T) {
	f := setup(t, 0)
	submit := func(parent string) string {
		extra := ""
		if parent != "" {
			extra = fmt.Sprintf(`,"predecessor_id":"%s"`, parent)
		}
		return f.call("POST", "/v1/jobs", `{"type":"demo.sleep","payload":{"secret":"hidden"}`+extra+"}", 201)["id"].(string)
	}
	root := submit("")
	child := submit(root)
	submit(child)
	list := func(reason string, n int) map[string]any {
		page := f.call("GET", "/v1/recovery?reason="+reason, "", 200)
		if int(page["total"].(float64)) != n {
			t.Fatal(page)
		}
		return page
	}
	list("waiting", 2)
	list("dead", 0)
	f.call("POST", "/v1/jobs/"+root+"/cancel", "", 200)
	page := list("cancelled", 2)
	for _, x := range page["jobs"].([]any) {
		j := x.(map[string]any)
		if j["blocker"] != root || j["affected"] != float64(2) || j["payload"] != nil {
			t.Fatal(j)
		}
	}
	f.call("POST", "/v1/jobs/"+child+"/cancel", "", 200)
	list("cancelled&blocker="+child, 1)
	list("cancelled&blocker="+root, 0)
	for range 26 {
		submit(root)
	}
	first := list("cancelled", 27)
	if len(first["jobs"].([]any)) != 25 || len(list("cancelled&after="+first["next_cursor"].(string), 27)["jobs"].([]any)) != 2 {
		t.Fatal("pagination")
	}
	f.call("GET", "/v1/recovery?application_id="+root, "", 400)
	f.call("GET", "/v1/recovery?reason=unknown", "", 400)
}
