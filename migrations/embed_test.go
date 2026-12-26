package migrations_test

import (
	"os"
	"reflect"
	"sync"
	"testing"

	"github.com/amgazal/relay-queue/internal/database"
	"github.com/amgazal/relay-queue/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestApply(t *testing.T) {
	url := os.Getenv("RELAY_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set RELAY_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	const schema = "relay_embed_test"
	if _, err = admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	cfg := admin.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Replicas that start together must not apply anything twice.
	var wg sync.WaitGroup
	counts := make([]int, 4)
	for i := range counts {
		wg.Go(func() {
			added, err := migrations.Apply(ctx, pool)
			if err != nil {
				t.Error(err)
			}
			counts[i] = len(added)
		})
	}
	wg.Wait()
	total := 0
	for _, n := range counts {
		total += n
	}
	if total != migrations.Latest || !database.Ready(ctx, pool) {
		t.Fatal("not ready", counts)
	}
	// An upgrade from the previous release adds only what is missing.
	if _, err = pool.Exec(ctx, "ALTER TABLE jobs DROP COLUMN result; DELETE FROM schema_migrations WHERE version>=11"); err != nil {
		t.Fatal(err)
	}
	if added, err := migrations.Apply(ctx, pool); err != nil || !reflect.DeepEqual(added, []int{11, 12, 13}) {
		t.Fatal(added, err)
	}
	for _, sql := range []string{"INSERT INTO schema_migrations(version) VALUES(14)", "DELETE FROM schema_migrations WHERE version IN (4,14)"} {
		if _, err = pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		if _, err = migrations.Apply(ctx, pool); err == nil {
			t.Fatal("accepted", sql)
		}
	}
}
