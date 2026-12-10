// Package application carries authenticated ownership through queue operations.
package application

import "context"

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
