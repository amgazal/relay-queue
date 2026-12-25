package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/amgazal/relay-queue/internal/queue"
)

const nodeHelp = "Each job needs a key and type, a payload, and limits within the documented ranges."

func (s server) submitWorkflow(w http.ResponseWriter, r *http.Request) {
	data, ok := readBody(w, r)
	if !ok {
		return
	}
	var input queue.WorkflowSubmission
	var nodes []json.RawMessage
	if !decodeFields(data, map[string]any{"name": &input.Name, "idempotency_key": &input.IdempotencyKey, "jobs": &nodes}) || !validKey(input.IdempotencyKey) {
		bad(w, "Supply name, jobs and an optional idempotency_key.")
		return
	}
	if len(nodes) > queue.MaxWorkflowJobs {
		bad(w, "A workflow holds at most 100 jobs.")
		return
	}
	for _, raw := range nodes {
		n := queue.Node{}
		v := defaults()
		fields := v.common()
		fields["key"], fields["after"] = &n.Key, &n.After
		if !decodeFields(raw, fields) || !v.valid() || !s.allowedKind(r.Context(), v.Type) {
			bad(w, nodeHelp)
			return
		}
		n.Delay = v.Delay
		n.Submission = queue.Submission{Kind: v.Type, Payload: v.Payload, Queue: v.Queue, Priority: v.Priority, MaxAttempts: v.Max, RetryInitial: v.Initial, RetryMax: v.Ceiling}
		input.Nodes = append(input.Nodes, n)
	}
	id, created, err := s.q.SubmitWorkflow(r.Context(), input, s.limit)
	if err != nil {
		workflowError(w, err)
		return
	}
	v, err := s.q.Workflow(r.Context(), id)
	if err != nil {
		workflowError(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	w.Header().Set("Location", "/v1/workflows/"+id)
	write(w, code, v)
}

func (s server) workflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid(id) {
		bad(w, "Invalid workflow ID.")
		return
	}
	var v queue.Workflow
	var err error
	switch r.Pattern {
	case "POST /v1/workflows/{id}/cancel":
		v, err = s.q.CancelWorkflow(r.Context(), id)
	case "POST /v1/workflows/{id}/retry":
		v, err = s.q.RetryWorkflow(r.Context(), id, s.limit)
	default:
		v, err = s.q.Workflow(r.Context(), id)
	}
	if err != nil {
		workflowError(w, err)
		return
	}
	write(w, http.StatusOK, v)
}

func (s server) listWorkflows(w http.ResponseWriter, r *http.Request) {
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
	rows, err := s.q.Workflows(r.Context(), after, limit+1)
	if err != nil {
		dbError(w, err)
		return
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		token := encodeCursor(rows[limit-1].Created, rows[limit-1].ID)
		next = &token
	}
	write(w, http.StatusOK, map[string]any{"workflows": rows, "next_cursor": next})
}

func workflowError(w http.ResponseWriter, err error) {
	var graph queue.GraphError
	switch {
	case errors.As(err, &graph):
		problem(w, http.StatusBadRequest, "INVALID_WORKFLOW", graph.Error())
	case errors.Is(err, queue.ErrWorkflowMissing):
		problem(w, http.StatusNotFound, "NOT_FOUND", "Workflow does not exist.")
	case errors.Is(err, queue.ErrTransition):
		problem(w, http.StatusConflict, "INVALID_TRANSITION", "Nothing to change. Cancel affects queued jobs and retry affects dead jobs.")
	default:
		dbError(w, err)
	}
}
