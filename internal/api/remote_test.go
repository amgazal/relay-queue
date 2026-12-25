package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amgazal/relay-queue/internal/metrics"
	"github.com/amgazal/relay-queue/internal/queue"
	"github.com/amgazal/relay-queue/internal/testdb"
)

func (f *fixture) app(name string) string {
	f.Helper()
	key := name + strings.Repeat("k", 32)
	digest := sha256.Sum256([]byte(key))
	if _, err := f.p.Exec(f.Context(), "WITH a AS (INSERT INTO applications(name) VALUES($1) RETURNING id) INSERT INTO application_keys(application_id,digest) SELECT id,$2 FROM a", name, digest[:]); err != nil {
		f.Fatal(err)
	}
	return key
}
func (f *fixture) as(key, method, path, body string, status int) map[string]any {
	f.Helper()
	r, err := f.request(method, path, body, key)
	if (err != nil && r.status != 204) || r.status != status {
		f.Fatalf("%s %s: want %d, got %d %v %v", method, path, status, r.status, r.data, err)
	}
	return r.data
}
func leased(data map[string]any) []map[string]any {
	var out []map[string]any
	for _, j := range data["jobs"].([]any) {
		out = append(out, j.(map[string]any))
	}
	return out
}

func TestRemoteWorkerLifecycle(t *testing.T) {
	f := setup(t, 0)
	shop, other := f.app("shop"), f.app("other")
	made := f.as(shop, "POST", "/v1/jobs", `{"type":"invoice.render","payload":{"n":7},"retry_initial_seconds":1,"retry_max_seconds":1}`, 201)
	path := "/v1/jobs/" + made["id"].(string)
	claim := `{"worker":"w1","types":["invoice.render"]}`

	// Another application, or a worker for another type, sees nothing.
	if got := leased(f.as(other, "POST", "/v1/claims", claim, 200)); len(got) != 0 {
		t.Fatal("claimed across applications", got)
	}
	if got := leased(f.as(shop, "POST", "/v1/claims", `{"worker":"w1","types":["email.send"]}`, 200)); len(got) != 0 {
		t.Fatal("claimed an unrequested type", got)
	}
	got := leased(f.as(shop, "POST", "/v1/claims", claim, 200))
	if len(got) != 1 || got[0]["payload"].(map[string]any)["n"] != 7.0 || got[0]["attempt"] != 1.0 {
		t.Fatal(got)
	}
	token := got[0]["lease_token"].(string)
	body := fmt.Sprintf(`{"lease_token":%q}`, token)
	f.as(shop, "POST", path+"/heartbeat", body, 200)
	f.as(other, "POST", path+"/heartbeat", body, 409)
	f.as(other, "POST", path+"/complete", body, 409)
	f.as(shop, "POST", path+"/complete", `{"lease_token":"11111111-1111-1111-1111-111111111111"}`, 409)
	f.as(shop, "POST", path+"/fail", fmt.Sprintf(`{"lease_token":%q,"error":"printer offline"}`, token), 204)
	f.as(shop, "POST", path+"/complete", body, 409) // The failed claim cannot finish later.
	if d := f.as(shop, "GET", path, "", 200); d["status"] != "queued" || d["last_error"] != "printer offline" {
		t.Fatal(d)
	}
	again := leased(f.as(shop, "POST", "/v1/claims", strings.Replace(claim, "}", `,"wait_seconds":5}`, 1), 200))
	if len(again) != 1 || again[0]["attempt"] != 2.0 {
		t.Fatal(again)
	}
	token = again[0]["lease_token"].(string)
	f.as(shop, "POST", path+"/complete", fmt.Sprintf(`{"lease_token":%q,"result":{"pdf":"s3://x"}}`, token), 204)
	if d := f.as(shop, "GET", path, "", 200); d["status"] != "succeeded" || d["result"].(map[string]any)["pdf"] != "s3://x" {
		t.Fatal(d)
	}
	if page := f.as(shop, "GET", "/v1/jobs", "", 200); page["jobs"].([]any)[0].(map[string]any)["result"] != nil {
		t.Fatal("results belong to single job reads")
	}
	if a := f.as(shop, "GET", path+"/attempts", "", 200); len(a["attempts"].([]any)) != 2 {
		t.Fatal(a)
	}
}

func TestRemotePermanentFailureAndLimits(t *testing.T) {
	f := setup(t, 0)
	shop := f.app("shop")
	id := f.as(shop, "POST", "/v1/jobs", `{"type":"a","payload":1}`, 201)["id"].(string)
	token := leased(f.as(shop, "POST", "/v1/claims", `{"worker":"w","types":["a"]}`, 200))[0]["lease_token"].(string)
	f.as(shop, "POST", "/v1/jobs/"+id+"/complete", fmt.Sprintf(`{"lease_token":%q,"result":%q}`, token, strings.Repeat("x", queue.MaxResult)), 413)
	f.as(shop, "POST", "/v1/jobs/"+id+"/fail", fmt.Sprintf(`{"lease_token":%q,"error":"bad input","retry":false}`, token), 204)
	if d := f.as(shop, "GET", "/v1/jobs/"+id, "", 200); d["status"] != "dead" {
		t.Fatal(d)
	}
	for _, wrong := range []string{`{}`, `{"worker":"w"}`, `{"worker":"","types":["a"]}`, `{"worker":"w","types":[]}`, `{"worker":"w","types":["a"],"limit":33}`,
		`{"worker":"w","types":["a"],"lease_seconds":4}`, `{"worker":"w","types":["a"],"wait_seconds":21}`, `{"worker":"w","types":["a"],"queues":["Bad Queue"]}`, `{"worker":"w","types":["a"],"extra":1}`} {
		f.as(shop, "POST", "/v1/claims", wrong, 400)
	}
	for _, wrong := range []string{`{}`, `{"lease_token":"x"}`, fmt.Sprintf(`{"lease_token":%q}`, token), fmt.Sprintf(`{"lease_token":%q,"error":" "}`, token)} {
		f.as(shop, "POST", "/v1/jobs/"+id+"/fail", wrong, 400)
	}
}

// A dead worker's job goes back to the queue, and its late answer is refused.
func TestRemoteLeaseExpiry(t *testing.T) {
	f := setup(t, 0)
	shop := f.app("shop")
	id := f.as(shop, "POST", "/v1/jobs", `{"type":"a","payload":1,"retry_max_seconds":1}`, 201)["id"].(string)
	token := leased(f.as(shop, "POST", "/v1/claims", `{"worker":"w","types":["a"]}`, 200))[0]["lease_token"].(string)
	if _, err := f.p.Exec(t.Context(), "UPDATE jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	f.as(shop, "POST", "/v1/jobs/"+id+"/complete", fmt.Sprintf(`{"lease_token":%q}`, token), 409)
	if n, err := queue.New(f.p).ReapExpired(t.Context(), 10); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	next := leased(f.as(shop, "POST", "/v1/claims", `{"worker":"w2","types":["a"],"wait_seconds":4}`, 200))
	if len(next) != 1 || next[0]["attempt"] != 2.0 || next[0]["lease_token"] == token {
		t.Fatal(next)
	}
}

func TestWaitingClaimWakes(t *testing.T) {
	p := testdb.Open(t)
	ctx, stop := context.WithCancel(t.Context())
	hub := queue.NewHub()
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx, queue.New(p)) }()
	defer func() { stop(); <-done }()
	h, err := WithPolicy(p, credential, 0, slog.New(slog.DiscardHandler), metrics.New(nil), Policy{Hub: hub, MaxInFlight: 1})
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	f := &fixture{t, p, s}
	time.Sleep(200 * time.Millisecond)
	type answer struct {
		took time.Duration
		jobs int
	}
	var fastest time.Duration = time.Hour
	for range 5 {
		got := make(chan answer, 1)
		began := time.Now()
		go func() {
			r, _ := f.request("POST", "/v1/claims", `{"worker":"w","types":["a"],"wait_seconds":5}`, credential)
			got <- answer{time.Since(began), len(leased(r.data))}
		}()
		time.Sleep(120 * time.Millisecond)
		// One ordinary slot is still free while the claim waits.
		f.call("POST", "/v1/jobs", `{"type":"a","payload":1}`, 201)
		sent := time.Since(began)
		a := <-got
		if a.jobs != 1 {
			t.Fatal(a)
		}
		fastest = min(fastest, a.took-sent)
	}
	if fastest > 100*time.Millisecond {
		t.Fatal("waiting claims were not woken", fastest)
	}
}

func TestRemoteWorkersShareWork(t *testing.T) {
	f := setup(t, 0)
	shop := f.app("shop")
	const total = 120
	for i := range total {
		f.as(shop, "POST", "/v1/jobs", fmt.Sprintf(`{"type":"a","payload":%d}`, i), 201)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Go(func() {
			for {
				r, err := f.request("POST", "/v1/claims", fmt.Sprintf(`{"worker":"w%d","types":["a"],"limit":5}`, w), shop)
				if err != nil {
					t.Error(err)
					return
				}
				batch := leased(r.data)
				if len(batch) == 0 {
					return
				}
				for _, j := range batch {
					id := j["id"].(string)
					r, _ := f.request("POST", "/v1/jobs/"+id+"/complete", fmt.Sprintf(`{"lease_token":%q}`, j["lease_token"]), shop)
					if r.status != 204 {
						t.Error(r)
					}
					mu.Lock()
					seen[id]++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	for id, n := range seen {
		if n != 1 {
			t.Fatal("ran twice", id)
		}
	}
	if len(seen) != total {
		t.Fatal("lost jobs", len(seen))
	}
}

func TestHostedProfileHasNoRemoteWorkers(t *testing.T) {
	p := testdb.Open(t)
	h, err := WithPolicy(p, credential, 0, slog.New(slog.DiscardHandler), metrics.New(nil), Policy{WebhooksOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	f := &fixture{t, p, s}
	f.call("POST", "/v1/claims", `{"worker":"w","types":["webhook.deliver"]}`, 404)
}
