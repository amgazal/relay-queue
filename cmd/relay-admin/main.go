// relay-admin uses operator database access. It has no HTTP listener.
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
)

func run(args []string) error {
	if len(args) == 2 && args[0] == "retention" {
		return preview(args[1])
	}
	if len(args) == 1 && args[0] == "migrate" {
		return migrate()
	}
	if len(args) == 2 && args[0] == "setup" {
		return setup(args[1])
	}
	if len(args) < 2 || (args[0] != "policy" && len(args) != 2) {
		return errors.New("usage: relay-admin migrate | setup NAME | retention DAYS | create NAME | issue APP_ID | revoke KEY_ID | disable APP_ID | policy APP_ID [--concurrency N --priority N --queues LIST --budget N]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := database.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	var id string
	switch args[0] {
	case "policy":
		id, err = policy(ctx, db, args[1:])
		if err != nil {
			return err
		}
	case "create":
		err = db.QueryRow(ctx, "INSERT INTO applications(name) VALUES($1) RETURNING id::text", args[1]).Scan(&id)
	case "issue":
		key := rand.Text() + rand.Text()
		digest := sha256.Sum256([]byte(key))
		err = db.QueryRow(ctx, "INSERT INTO application_keys(application_id,digest) SELECT id,$2 FROM applications WHERE id=$1 AND status='active' RETURNING id::text", args[1], digest[:]).Scan(&id)
		if err == nil {
			_, err = fmt.Println(id, key)
			return err
		}
	case "revoke":
		err = db.QueryRow(ctx, "UPDATE application_keys SET revoked_at=coalesce(revoked_at,now()) WHERE id=$1 RETURNING id::text", args[1]).Scan(&id)
	case "disable":
		err = db.QueryRow(ctx, "UPDATE applications SET status='disabled' WHERE id=$1 RETURNING id::text", args[1]).Scan(&id)
	default:
		return errors.New("unknown administrative operation")
	}
	if err != nil {
		return errors.New("administrative operation failed")
	}
	_, err = fmt.Println(id)
	return err
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
