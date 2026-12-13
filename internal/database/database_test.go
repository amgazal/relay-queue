package database

import (
	"os"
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
	for _, sql := range []string{"INSERT INTO schema_migrations VALUES (10)", "DELETE FROM schema_migrations WHERE version IN (3,10)", "DROP TABLE schema_migrations"} {
		if _, err := p.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		if Ready(ctx, p) {
			t.Fatal("accepted incompatible schema", sql)
		}
	}
}

func TestSecretFile(t *testing.T) {
	path := t.TempDir() + "/secret"
	t.Setenv("TEST_RELAY_CANARY_FILE", path)
	if _, err := Secret("TEST_RELAY_CANARY"); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := os.WriteFile(path, []byte("canary\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if value, err := Secret("TEST_RELAY_CANARY"); err != nil || value != "canary" {
		t.Fatal("wrong file data")
	}
	t.Setenv("TEST_RELAY_CANARY", "canary")
	if _, err := Secret("TEST_RELAY_CANARY"); err == nil || strings.Contains(err.Error(), "canary") {
		t.Fatal("ambiguous secret or disclosure")
	}
}
