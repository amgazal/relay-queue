package queue

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amgazal/relay-queue/internal/application"
)

func node(key string, after ...string) Node {
	return Node{Key: key, After: after, Submission: Submission{Kind: "demo.noop", Payload: []byte("{}"), Queue: "default", MaxAttempts: 3, RetryInitial: 1, RetryMax: 300}}
}

func TestWorkflowGraphRules(t *testing.T) {
	for want, nodes := range map[string][]Node{
		"1 to 100 jobs":         {},
		"used twice":            {node("a"), node("a")},
		"not in this workflow":  {node("a", "ghost")},
		"lists \"a\" twice":     {node("a"), node("b", "a", "a")},
		"in a loop: a, b":       {node("a", "b"), node("b", "a"), node("c")},
		"in a loop: self":       {node("self", "self")},
		"letters, digits, dots": {node("no spaces")},
	} {
		_, err := WorkflowSubmission{Name: "w", Nodes: nodes}.check()
		var graph GraphError
		if !errors.As(err, &graph) || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	order, err := WorkflowSubmission{Name: "w", Nodes: []Node{node("d", "b", "c"), node("b", "a"), node("c", "a"), node("a")}}.check()
	if err != nil || order[0] != 3 || order[3] != 0 {
		t.Fatal(order, err)
	}
}

func TestWorkflowDiamond(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	key := "once"
	w := WorkflowSubmission{Name: "diamond", IdempotencyKey: &key, Nodes: []Node{node("report", "east", "west"), node("east", "load"), node("west", "load"), node("load")}}
	id, created, err := q.SubmitWorkflow(ctx, w, 0)
	check(t, err)
	again, repeated, err := q.SubmitWorkflow(ctx, w, 0)
	check(t, err)
	if !created || repeated || again != id {
		t.Fatal("replay created work")
	}
	w.Nodes[0].Priority = 4
	if _, _, err = q.SubmitWorkflow(ctx, w, 0); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	take := func(n int) []Claim {
		t.Helper()
		got, err := q.Claim(ctx, "w", 10, time.Minute)
		check(t, err)
		if len(got) != n {
			t.Fatalf("claimed %d, want %d", len(got), n)
		}
		return got
	}
	check(t, q.Complete(ctx, take(1)[0].Ownership))
	pair := take(2)
	check(t, q.Complete(ctx, pair[0].Ownership))
	take(0)
	check(t, q.FailPermanent(ctx, pair[1].Ownership, "stop"))
	take(0)
	state, err := q.Workflow(ctx, id)
	check(t, err)
	if state.Status != "failed" || state.Counts["queued"] != 1 {
		t.Fatal(state)
	}
	_, err = q.RetryWorkflow(ctx, id, 0)
	check(t, err)
	check(t, q.Complete(ctx, take(1)[0].Ownership))
	check(t, q.Complete(ctx, take(1)[0].Ownership))
	state, err = q.Workflow(ctx, id)
	check(t, err)
	if state.Status != "succeeded" || state.Completed == nil || len(state.Critical) != 3 || state.Critical[0] != "load" || state.Critical[2] != "report" {
		t.Fatalf("%+v", state)
	}
	if _, err = q.RetryWorkflow(ctx, id, 0); !errors.Is(err, ErrTransition) {
		t.Fatal(err)
	}
	other := application.WithID(ctx, "11111111-1111-1111-1111-111111111111")
	if _, err = q.Workflow(other, id); !errors.Is(err, ErrWorkflowMissing) {
		t.Fatal("crossed applications", err)
	}
	if _, err = q.CancelWorkflow(other, id); !errors.Is(err, ErrWorkflowMissing) {
		t.Fatal("crossed applications", err)
	}
}

func TestWorkflowCancel(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	id, _, err := q.SubmitWorkflow(ctx, WorkflowSubmission{Name: "stop", Nodes: []Node{node("a"), node("b", "a"), node("c", "b")}}, 0)
	check(t, err)
	running := claim(t, q)
	state, err := q.CancelWorkflow(ctx, id)
	check(t, err)
	if state.Status != "running" || state.Counts["cancelled"] != 2 {
		t.Fatal(state)
	}
	check(t, q.Complete(ctx, running.Ownership))
	state, err = q.Workflow(ctx, id)
	check(t, err)
	if state.Status != "cancelled" {
		t.Fatal(state)
	}
}

func TestWorkflowIsAtomic(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	nodes := []Node{node("a"), node("b", "a"), node("c", "b")}
	if _, _, err := q.SubmitWorkflow(ctx, WorkflowSubmission{Name: "big", Nodes: nodes}, 2); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	_, err := q.pool.Exec(ctx, "UPDATE applications SET allowed_queues='{mail}'")
	check(t, err)
	if _, _, err := q.SubmitWorkflow(ctx, WorkflowSubmission{Name: "route", Nodes: nodes}, 0); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
	var left int
	check(t, q.pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM jobs)+(SELECT count(*) FROM workflows)+(SELECT count(*) FROM workflow_edges)").Scan(&left))
	if left != 0 {
		t.Fatal("rejected workflow left rows", left)
	}
}

// Random graphs, eight workers, simulated crashes and concurrent operators.
// No job may start before its prerequisites, and nothing may be left behind.
func TestWorkflowConcurrency(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	const graphs, size = 40, 12
	random := rand.New(rand.NewPCG(7, 7))
	for g := range graphs {
		var nodes []Node
		for i := range size {
			var after []string
			for p := range i {
				if random.IntN(3) == 0 {
					after = append(after, fmt.Sprint("n", p))
				}
			}
			n := node(fmt.Sprint("n", i), after...)
			n.MaxAttempts = 50
			nodes = append(nodes, n)
		}
		random.Shuffle(len(nodes), func(i, j int) { nodes[i], nodes[j] = nodes[j], nodes[i] })
		_, _, err := q.SubmitWorkflow(ctx, WorkflowSubmission{Name: fmt.Sprint("g", g), Nodes: nodes}, 0)
		check(t, err)
	}
	var done, crashes atomic.Int64
	deadline := time.Now().Add(60 * time.Second)
	check(t, parallel(8, func(i int) error {
		for done.Load() < graphs*size {
			if time.Now().After(deadline) {
				return errors.New("workflows stalled")
			}
			batch, err := q.Claim(ctx, fmt.Sprint(i), 2, 150*time.Millisecond)
			if err != nil {
				return err
			}
			for _, c := range batch {
				if rand.IntN(12) == 0 { // Vanish without finishing.
					crashes.Add(1)
					continue
				}
				if err := q.Complete(ctx, c.Ownership); err == nil {
					done.Add(1)
				} else if !errors.Is(err, ErrLeaseLost) {
					return err
				}
			}
			if len(batch) == 0 {
				if _, err := q.ReapExpired(ctx, 20); err != nil {
					return err
				}
				if _, err := q.pool.Exec(ctx, "UPDATE jobs SET available_at=now() WHERE state='queued' AND available_at>now()"); err != nil && !strings.Contains(err.Error(), "deadlock") {
					return err
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		return nil
	}))
	var early, unfinished int
	check(t, q.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM workflow_edges e JOIN jobs p ON p.id=e.parent_id
 JOIN job_attempts a ON a.job_id=e.child_id WHERE a.started_at<p.completed_at),(SELECT count(*) FROM jobs WHERE state<>'succeeded' OR unmet<>0)`).Scan(&early, &unfinished))
	if early != 0 || unfinished != 0 || crashes.Load() == 0 {
		t.Fatal("early starts", early, "unfinished", unfinished, "crashes", crashes.Load())
	}
}

func TestListenWakes(t *testing.T) {
	ctx := t.Context()
	q := database(t)
	// Notifications reach every schema in the database, and other packages test
	// at the same time, so listen on a route only this test uses.
	q.Routes = []string{"listen_wakes"}
	wakes := make(chan struct{}, 100)
	go func() { _ = q.Listen(ctx, func() { wakes <- struct{}{} }) }()
	wait := func(why string) {
		t.Helper()
		select {
		case <-wakes:
		case <-time.After(3 * time.Second):
			t.Fatal("no wake for", why)
		}
	}
	quiet := func(why string) {
		t.Helper()
		select {
		case <-wakes:
			t.Fatal("unexpected wake for", why)
		case <-time.After(100 * time.Millisecond):
		}
	}
	wait("connection")
	_, _, err := q.Submit(ctx, Submission{Kind: "x", Payload: []byte("{}"), Queue: "listen_wakes"}, 60, 0)
	check(t, err)
	quiet("delayed job")
	submit(t, q, Submission{Kind: "x", Payload: []byte("{}"), Queue: "other"})
	quiet("another route")
	nodes := []Node{node("a"), node("b"), node("c", "a", "b")}
	for i := range nodes {
		nodes[i].Queue = "listen_wakes"
	}
	id, _, err := q.SubmitWorkflow(ctx, WorkflowSubmission{Name: "w", Nodes: nodes}, 0)
	check(t, err)
	wait("roots")
	quiet("held job")
	pair, err := q.Claim(ctx, "w", 2, time.Minute)
	check(t, err)
	check(t, q.Complete(ctx, pair[0].Ownership))
	quiet("one of two prerequisites")
	check(t, q.FailPermanent(ctx, pair[1].Ownership, "stop"))
	_, err = q.RetryWorkflow(ctx, id, 0)
	check(t, err)
	wait("retry")
	check(t, q.Complete(ctx, claim(t, q).Ownership))
	wait("released job")
}
