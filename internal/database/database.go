// Package database centralizes the connection policy for Relay processes.
package database

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func config() (*pgxpool.Config, error) {
	raw := os.Getenv("RELAY_DATABASE_URL")
	if raw == "" {
		return nil, errors.New("RELAY_DATABASE_URL is required")
	}
	c, err := pgxpool.ParseConfig(raw)
	if err != nil {
		return nil, errors.New("invalid RELAY_DATABASE_URL")
	}
	if c.MinConns < 0 || c.MinConns > c.MaxConns || c.MinIdleConns < 0 || c.MinIdleConns > c.MaxConns || c.HealthCheckPeriod <= 0 || c.MaxConnLifetime <= 0 || c.MaxConnIdleTime <= 0 || c.MaxConnLifetimeJitter < 0 {
		return nil, errors.New("invalid database pool bounds or durations")
	}
	db := c.ConnConfig
	if db.ConnectTimeout == 0 {
		db.ConnectTimeout = 5 * time.Second
	}
	switch os.Getenv("RELAY_ENV") {
	case "", "development":
	case "production":
		// Inspect the effective configuration including libpq environment overrides.
		tls := db.TLSConfig
		if tls == nil || tls.InsecureSkipVerify || tls.ServerName == "" || len(db.Fallbacks) != 0 {
			return nil, errors.New("production requires one PostgreSQL host with sslmode=verify-full")
		}
		if db.Password == "" || db.Password == "relay_local" {
			return nil, errors.New("production requires a non-default database password")
		}
	default:
		return nil, errors.New("invalid RELAY_ENV")
	}
	return c, nil
}

func Open(ctx context.Context) (*pgxpool.Pool, error) {
	c, err := config()
	if err != nil {
		return nil, err
	}
	p, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, errors.New("database pool initialization failed")
	}
	return p, nil
}

// Ready checks the same database and search path that actual work will use.
func Ready(ctx context.Context, p *pgxpool.Pool) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var ready bool
	err := p.QueryRow(ctx, `SELECT current_setting('transaction_read_only')='off'
 AND array_agg(version ORDER BY version)=ARRAY[1,2,3,4,5,6]
 AND to_regclass('jobs') IS NOT NULL AND to_regclass('job_attempts') IS NOT NULL
 AND to_regclass('schedules') IS NOT NULL AND to_regclass('applications') IS NOT NULL
 AND to_regclass('application_keys') IS NOT NULL FROM schema_migrations`).Scan(&ready)
	return err == nil && ready
}
