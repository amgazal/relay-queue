package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/amgazal/relay-queue/internal/database"
	"github.com/amgazal/relay-queue/migrations"
	"github.com/jackc/pgx/v5"
)

func migrate() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	db, err := database.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	// A database container may still be starting when this runs.
	for ctx.Err() == nil {
		if err = db.Ping(ctx); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	added, err := migrations.Apply(ctx, db)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Schema is at version %d. Added %d.\n", migrations.Latest, len(added))
	return nil
}

// setup creates an application and its first key together, and prints only the
// key so a script can store it.
func setup(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := database.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	key := rand.Text() + rand.Text()
	digest := sha256.Sum256([]byte(key))
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, "INSERT INTO applications(name) VALUES($1) RETURNING id::text", name).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO application_keys(application_id,digest) VALUES($1,$2)", id, digest[:])
		return err
	})
	if err != nil {
		return errors.New("cannot create the application; run migrate first and use a new name")
	}
	fmt.Println(key)
	return nil
}
