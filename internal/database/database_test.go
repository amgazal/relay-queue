package database

import (
	"strings"
	"testing"
	"time"

	"github.com/amgazal/relay-queue/internal/testdb"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestConfig(t *testing.T) {
	t.Setenv("RELAY_ENV", "production")
	const base = "postgres://relay:canary@db.example/queue?"
	for _, suffix := range []string{"sslmode=disable", "sslmode=require", "sslmode=verify-ca", "sslmode=prefer", "sslmode=verify-full&pool_max_conns=2&pool_min_conns=3", "sslmode=verify-full&pool_health_check_period=0s", "sslmode=bad"} {
		t.Setenv("RELAY_DATABASE_URL", base+suffix)
		if _, err := config(); err == nil || strings.Contains(err.Error(), "canary") {
			t.Fatal("unsafe configuration or diagnostic", suffix)
		}
	}
	t.Setenv("RELAY_DATABASE_URL", base+"sslmode=verify-full&pool_max_conns=3&default_query_exec_mode=exec")
	c, err := config()
	if err != nil || c.MaxConns != 3 || c.ConnConfig.ConnectTimeout != 5*time.Second {
		t.Fatal("valid configuration rejected", err)
	}
	t.Setenv("RELAY_ENV", "prod")
	if _, err = config(); err == nil {
		t.Fatal("accepted unknown environment")
	}
}

func TestReady(t *testing.T) {
	p := testdb.Open(t)
	ctx := t.Context()
	if !Ready(ctx, p) {
		t.Fatal("migrated database unavailable")
	}
	cfg := p.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	readonly, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer readonly.Close()
	if readonly.Ping(ctx) != nil || Ready(ctx, readonly) {
		t.Fatal("expected reachable but unready read-only database")
	}
	for _, sql := range []string{"INSERT INTO schema_migrations VALUES (7)", "DELETE FROM schema_migrations WHERE version IN (3,7)", "DROP TABLE schema_migrations"} {
		if _, err := p.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		if Ready(ctx, p) {
			t.Fatal("accepted incompatible schema", sql)
		}
	}
}
