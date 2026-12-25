package api

import (
	"strings"
	"testing"
)

func TestWorkflowEndpoints(t *testing.T) {
	f := setup(t, 0)
	body := `{"name":"nightly","idempotency_key":"n1","jobs":[
 {"key":"extract","type":"demo.noop","payload":{}},
 {"key":"clean","type":"demo.noop","payload":{},"after":["extract"]},
 {"key":"chart","type":"demo.noop","payload":{},"after":["extract"],"max_attempts":2},
 {"key":"send","type":"demo.noop","payload":{},"after":["clean","chart"]}]}`
	made := f.call("POST", "/v1/workflows", body, 201)
	id := made["id"].(string)
	if made["status"] != "running" || len(made["jobs"].([]any)) != 4 {
		t.Fatal(made)
	}
	if again := f.call("POST", "/v1/workflows", body, 200); again["id"] != id {
		t.Fatal("replay", again)
	}
	f.call("POST", "/v1/workflows", strings.Replace(body, "nightly", "other", 1), 409)
	for _, wrong := range []string{
		`{"name":"x","jobs":[]}`,
		`{"name":"x"}`,
		`{"name":"x","jobs":[{"key":"a","type":"demo.noop","payload":{},"after":["b"]}]}`,
		`{"name":"x","jobs":[{"key":"a","type":"demo.noop","payload":{},"after":["a"]}]}`,
		`{"name":"x","jobs":[{"key":"a","type":"demo.noop","payload":{},"predecessor_id":"b"}]}`,
		`{"name":"x","jobs":[{"key":"a","type":"demo.noop"}]}`,
		`{"name":"x","jobs":[{"key":"a","type":"demo.noop","payload":{},"max_attempts":0}]}`,
		`{"name":"x","jobs":[` + strings.Repeat(`{"key":"a","type":"demo.noop","payload":{}},`, 100) + `{"key":"a","type":"demo.noop","payload":{}}]}`,
	} {
		f.call("POST", "/v1/workflows", wrong, 400)
	}
	job := made["jobs"].([]any)[0].(map[string]any)
	detail := f.call("GET", "/v1/jobs/"+job["id"].(string), "", 200)
	if detail["workflow_id"] != id || detail["workflow_key"] != job["key"] {
		t.Fatal(detail)
	}
	f.call("POST", "/v1/workflows", `{"name":"second","jobs":[{"key":"a","type":"demo.noop","payload":{}}]}`, 201)
	first := f.call("GET", "/v1/workflows?limit=1", "", 200)
	if len(first["workflows"].([]any)) != 1 || first["next_cursor"] == nil {
		t.Fatal(first)
	}
	rest := f.call("GET", "/v1/workflows?cursor="+first["next_cursor"].(string), "", 200)
	if len(rest["workflows"].([]any)) != 1 || rest["next_cursor"] != nil {
		t.Fatal(rest)
	}
	f.call("POST", "/v1/workflows/"+id+"/retry", "", 409)
	stopped := f.call("POST", "/v1/workflows/"+id+"/cancel", "", 200)
	if stopped["status"] != "cancelled" {
		t.Fatal(stopped)
	}
	f.call("GET", "/v1/workflows/nope", "", 400)
	f.call("GET", "/v1/workflows/11111111-1111-1111-1111-111111111111", "", 404)
	f.call("GET", "/v1/workflows?status=x", "", 400)
}
