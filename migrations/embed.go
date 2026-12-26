// Package migrations carries Relay's schema inside its binaries.
package migrations

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed 0*.sql
var files embed.FS

// Latest is the schema version this build needs.
const Latest = 13

// Apply brings the schema up to date in one transaction and returns the
// versions it added. It uses the same lock and ledger as apply.psql, so the two
// can be mixed. Existing data is kept.
func Apply(ctx context.Context, pool *pgxpool.Pool) ([]int, error) {
	names, err := fs.Glob(files, "0*.sql")
	if err != nil || len(names) != Latest {
		return nil, errors.New("incomplete migration set")
	}
	var added []int
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(78235619)"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (version integer PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return err
		}
		var current int
		var gaps bool
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(version),0), count(*) <> coalesce(max(version),0) FROM schema_migrations").Scan(&current, &gaps); err != nil {
			return err
		}
		if gaps {
			return errors.New("incomplete Relay migration history")
		}
		if current > Latest {
			return fmt.Errorf("schema version %d is newer than this build", current)
		}
		for i := current; i < Latest; i++ {
			sql, err := files.ReadFile(names[i])
			if err != nil {
				return err
			}
			if !strings.HasPrefix(names[i], fmt.Sprintf("%03d_", i+1)) {
				return errors.New("migrations are out of order")
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("migration %03d: %w", i+1, err)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations(version) VALUES($1)", i+1); err != nil {
				return err
			}
			added = append(added, i+1)
		}
		return nil
	})
	return added, err
}
