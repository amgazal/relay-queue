package api

import (
	"strings"
	"testing"

	"github.com/amgazal/relay-queue/internal/queue"
)

func TestBatchEndpoint(t *testing.T) {
	f := setup(t, 0)
	body := `{"jobs":[{"type":"a","payload":1,"idempotency_key":"one"},{"type":"b","payload":{"x":2},"queue":"reports","priority":3}]}`
	reply := f.call("POST", "/v1/jobs/batch", body, 201)
	jobs := reply["jobs"].([]any)
	second := jobs[1].(map[string]any)
	if reply["created"] != 2.0 || len(jobs) != 2 || second["type"] != "b" || second["queue"] != "reports" || second["created"] != true {
		t.Fatal(reply)
	}
	only := `{"jobs":[{"type":"a","payload":1,"idempotency_key":"one"}]}`
	replay := f.call("POST", "/v1/jobs/batch", only, 200)
	if replay["created"] != 0.0 || replay["jobs"].([]any)[0].(map[string]any)["id"] != jobs[0].(map[string]any)["id"] {
		t.Fatal(replay)
	}
	f.call("POST", "/v1/jobs/batch", `{"jobs":[{"type":"new","payload":1},{"type":"z","payload":1,"idempotency_key":"one"}]}`, 409)
	// The answer says which job was wrong.
	wrong := f.call("POST", "/v1/jobs/batch", `{"jobs":[{"type":"new","payload":1},{"type":"new"}]}`, 400)
	if !strings.Contains(wrong["error"].(map[string]any)["message"].(string), "jobs[1]") {
		t.Fatal(wrong)
	}
	many := strings.TrimSuffix(strings.Repeat(`{"type":"new","payload":1},`, queue.MaxBatch+1), ",")
	for _, bad := range []string{`{}`, `{"jobs":[]}`, `{"jobs":[1]}`, `{"jobs":[` + many + `]}`,
		`{"jobs":[{"type":"new","payload":1,"predecessor_id":"` + second["id"].(string) + `"}]}`} {
		f.call("POST", "/v1/jobs/batch", bad, 400)
	}
	if rows := f.call("GET", "/v1/jobs?type=new", "", 200)["jobs"].([]any); len(rows) != 0 {
		t.Fatalf("a refused batch left %d jobs", len(rows))
	}
}
