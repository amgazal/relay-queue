package main

import (
	"log/slog"
	"testing"
)

func TestInvalidCredential(t *testing.T) {
	t.Setenv("RELAY_DATABASE_URL", "postgres://localhost/relay")
	t.Setenv("RELAY_API_KEY", "invalid key")
	if run(t.Context(), slog.Default()) == nil {
		t.Fatal("accepted invalid key")
	}
}
