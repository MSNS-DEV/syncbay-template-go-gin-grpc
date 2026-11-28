// Package testdb gives integration tests a freshly created and migrated PostgreSQL database.
// Tests using it are behind the "integration" build tag and need TEST_DATABASE_URL (any database on
// the server; the helper creates its own). A separate database per test package keeps
// LISTEN/NOTIFY traffic (which is per database) isolated when packages run in parallel.
package testdb

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
)

// Quiet is a logger that discards everything.
var Quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// Fresh drops and recreates database name, runs the migrations and returns a store on it.
func Fresh(t testing.TB, name string, maxConns int32) (*store.Store, string) {
	t.Helper()
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	id := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+id+" WITH (FORCE)"); err != nil {
		t.Fatalf("drop database: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+id); err != nil {
		t.Fatalf("create database: %v", err)
	}
	_ = admin.Close(ctx)

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("TEST_DATABASE_URL: %v", err)
	}
	u.Path = "/" + name
	dsn := u.String()
	pool, err := store.Connect(ctx, dsn, maxConns)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(ctx, pool, Quiet); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &store.Store{Pool: pool}, dsn
}
