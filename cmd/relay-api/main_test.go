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

func TestInvalidPolicy(t *testing.T) {
	t.Setenv("RELAY_MAX_IN_FLIGHT", "0")
	if _, err := policy(); err == nil {
		t.Fatal("accepted zero")
	}
	t.Setenv("RELAY_MAX_IN_FLIGHT", "12")
	t.Setenv("RELAY_WEBHOOKS_ONLY", "maybe")
	if _, err := policy(); err == nil {
		t.Fatal("accepted malformed boolean")
	}
}
