package queue

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgreSQL often gathers statistics while the queue is empty and then expects
// it to stay that way. Work on one job must not read the whole backlog.
func TestBacklogCostPerJobStaysFlat(t *testing.T) {
	q := database(t)
	// One connection does all the work, so its statistics can be flushed.
	config := q.pool.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), config)
	check(t, err)
	t.Cleanup(single.Close)
	q = New(single)

	exec(t, q, "INSERT INTO jobs(kind,payload,state,completed_at) SELECT 'email','{}','succeeded',now() FROM generate_series(1,5000)")
	exec(t, q, "ANALYZE jobs")
	exec(t, q, "INSERT INTO jobs(kind,payload) SELECT 'email','{}' FROM generate_series(1,5000)")

	read := func() (n int64) {
		exec(t, q, "SELECT pg_stat_force_next_flush()")
		check(t, single.QueryRow(t.Context(), "SELECT coalesce(idx_tup_fetch,0)+seq_tup_read FROM pg_stat_user_tables WHERE relid='jobs'::regclass").Scan(&n))
		return n
	}
	before := read()
	const jobs = 20
	for range jobs {
		check(t, q.Complete(t.Context(), claim(t, q).Ownership))
	}
	if each := (read() - before) / jobs; each > 200 {
		t.Fatalf("each job read %d rows with 5,000 waiting", each)
	}
}
