package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amgazal/relay-queue/internal/testdb"
)

// Polling is set far beyond the assertions, so only notifications can pass them.
func TestNotifyStartsWork(t *testing.T) {
	p := testdb.Open(t)
	c := settings("notified")
	c.Concurrency, c.Poll, c.Notify = 4, time.Minute, true
	release := make(chan struct{})
	started := make(chan struct{}, 10)
	start(t, p, c, Registry{
		"quick": func(context.Context, json.RawMessage) error { started <- struct{}{}; return nil },
		"hold":  func(context.Context, json.RawMessage) error { started <- struct{}{}; <-release; return nil },
	})
	time.Sleep(300 * time.Millisecond)
	begin := time.Now()
	enqueue(t, p, "quick", 1, "{}")
	await1(t, started)
	if took := time.Since(begin); took > 2*time.Second {
		t.Fatal("slow start", took)
	}
	// One statement sends one notification, yet every free slot must wake.
	_, err := p.Exec(t.Context(), "INSERT INTO jobs(kind,payload) SELECT 'hold','{}' FROM generate_series(1,4)")
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		await1(t, started)
	}
	close(release)
	eventually(t, p, "SELECT count(*)=5 FROM jobs WHERE state='succeeded'")
}

func TestNotifySurvivesDisconnect(t *testing.T) {
	p := testdb.Open(t)
	c := settings("reconnect")
	c.Concurrency, c.Notify = 2, true
	started := make(chan struct{}, 10)
	start(t, p, c, Registry{"quick": func(context.Context, json.RawMessage) error { started <- struct{}{}; return nil }})
	time.Sleep(300 * time.Millisecond)
	// Drop only this test's listener: other packages listen on the same database.
	tag, err := p.Exec(t.Context(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query='LISTEN relay_ready' AND application_name=current_setting('application_name')")
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatal("no listener", err)
	}
	enqueue(t, p, "quick", 1, "{}")
	await1(t, started)
	eventually(t, p, "SELECT count(*)>0 FROM pg_stat_activity WHERE query='LISTEN relay_ready' AND application_name=current_setting('application_name')")
}

func await1(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("job did not start")
	}
}
