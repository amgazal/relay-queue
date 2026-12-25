package queue

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Listen calls wake whenever work may be ready on one of this queue's routes.
// It holds its own connection, separate from the pool, and returns when that
// connection fails or ctx ends. Notifications are hints: callers keep polling.
func (q *Queue) Listen(ctx context.Context, wake func()) error {
	conn, err := pgx.ConnectConfig(ctx, q.pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() {
		bounded, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		_ = conn.Close(bounded)
	}()
	if _, err = conn.Exec(ctx, "LISTEN relay_ready"); err != nil {
		return err
	}
	q.Metrics.Listening.Set(1)
	defer q.Metrics.Listening.Set(0)
	// Work may have arrived before LISTEN took effect.
	wake()
	routes := q.Routes
	if routes == nil {
		routes = []string{"default"}
	}
	for {
		note, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if slices.Contains(routes, note.Payload) {
			q.Metrics.Wakeups.Inc()
			wake()
		}
	}
}
