// Package testpg gives each test its own database on the test servers.
package testpg

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"ferry/internal/auth"

	"github.com/jackc/pgx/v5"
)

// Server is one of the two test servers.
type Server struct{ host, internal string }

// Old and New match test/compose.yaml.
var (
	Old = Server{envOr("FERRY_TEST_OLD", "127.0.0.1:55432"), envOr("FERRY_TEST_OLD_INTERNAL", "pg-old:5432")}
	New = Server{envOr("FERRY_TEST_NEW", "127.0.0.1:55433"), envOr("FERRY_TEST_NEW_INTERNAL", "pg-new:5432")}
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func dsn(host, db string) string {
	return fmt.Sprintf("postgres://postgres:test-only@%s/%s?sslmode=disable", host, db)
}

// DB is a throwaway database.
type DB struct {
	// DSN is for this machine; Internal is for the other test server.
	DSN, Internal string
}

// Create makes a database and drops it when the test ends. Without test
// servers the test is skipped, or fails when FERRY_TEST_REQUIRED is set.
func (s Server) Create(t testing.TB) DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn(s.host, "postgres"))
	if err != nil {
		if os.Getenv("FERRY_TEST_REQUIRED") != "" {
			t.Fatalf("test database: %v", err)
		}
		t.Skip("test databases are not running; start them with: make test-db")
	}
	secret, _ := auth.NewSecret("")
	name := "t_" + strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(secret))[:16]
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	return DB{dsn(s.host, name), dsn(s.internal, name)}
}

// Exec runs SQL and fails the test on error.
func (d DB) Exec(t testing.TB, sql string, args ...any) {
	t.Helper()
	c, err := pgx.Connect(context.Background(), d.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// Value returns the first column of the first row as text.
func (d DB) Value(t testing.TB, sql string, args ...any) (v string) {
	t.Helper()
	c, err := pgx.Connect(context.Background(), d.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	if err := c.QueryRow(context.Background(), "SELECT ("+sql+")::text", args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}
