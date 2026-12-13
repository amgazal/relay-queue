package main

import (
	"context"
	"errors"
	"flag"
	"strings"

	"github.com/amgazal/relay-queue/internal/queue"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Apply only named fields in one UPDATE. Concurrent disjoint edits compose.
func policy(ctx context.Context, db *pgxpool.Pool, args []string) (string, error) {
	flags := flag.NewFlagSet("policy", flag.ContinueOnError)
	cap := flags.Int("concurrency", 0, "global running limit (0 unlimited)")
	priority := flags.Int("priority", 1000, "highest priority (0 to 1000)")
	budget := flags.Int("budget", 0, "submissions/minute (0 unlimited)")
	routes := flags.String("queues", "", "comma-separated queue names or * for all")
	if err := flags.Parse(args[1:]); err != nil {
		return "", err
	}
	if flags.NArg() != 0 || flags.NFlag() == 0 || *cap < 0 || *cap > 2147483647 || *priority < 0 || *priority > 1000 || *budget < 0 || *budget > 2147483647 {
		flags.PrintDefaults()
		return "", errors.New("supply at least one valid policy option with nonnegative 32-bit values")
	}
	var c, p, b *int
	var queues []string
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "concurrency":
			c = cap
		case "priority":
			p = priority
		case "budget":
			b = budget
		case "queues":
			queues = strings.Split(*routes, ",")
			if *routes == "*" {
				queues = []string{}
			}
		}
	})
	if len(queues) > 64 {
		return "", errors.New("use at most 64 queues")
	}
	for _, route := range queues {
		if !queue.ValidRoute(route) {
			return "", errors.New("use valid queue names separated by commas or '*'")
		}
	}
	var id string
	err := db.QueryRow(ctx, `UPDATE applications SET max_concurrent=coalesce($2,max_concurrent),
 max_priority=coalesce($3,max_priority),submissions_per_minute=coalesce($4,submissions_per_minute),
 allowed_queues=coalesce($5,allowed_queues) WHERE id=$1 RETURNING id::text`, args[0], c, p, b, queues).Scan(&id)
	if err != nil {
		return "", errors.New("policy update failed, check application ID and operator grants")
	}
	return id, nil
}
