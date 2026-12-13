// Package application carries authenticated ownership through queue operations.
package application

import (
	"context"
	"github.com/jackc/pgx/v5"
)

type actorKey struct{}

func WithActor(ctx context.Context, credential string) context.Context {
	return context.WithValue(ctx, actorKey{}, credential)
}

// BindActor is transaction-local so a pooled connection cannot leak identity.
func BindActor(ctx context.Context, tx pgx.Tx) error {
	actor, _ := ctx.Value(actorKey{}).(string)
	_, err := tx.Exec(ctx, "SELECT set_config('relay.actor',$1,true)", actor)
	return err
}

const Legacy = "00000000-0000-0000-0000-000000000000"

type contextKey struct{}

func WithID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, contextKey{}, id)
}

// ID defaults to the migrated application for trusted pre-migration Go callers.
func ID(ctx context.Context) string {
	if id, ok := ctx.Value(contextKey{}).(string); ok {
		return id
	}
	return Legacy
}
