// Package storetest runs a test against every database zrno supports:
// always SQLite, and PostgreSQL too when ZRNO_PG_DSN is set, e.g.
//
//	ZRNO_PG_DSN=postgres://postgres:pw@127.0.0.1:55432/postgres?sslmode=disable
//
// (make test-pg starts a throwaway PostgreSQL in Docker and sets it).
// Every PostgreSQL run gets its own fresh database, dropped afterwards.
// Import it only from _test files: that keeps the PostgreSQL driver out of
// the box binary.
package storetest

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	"pocketops/dashboard/store"
)

// Each runs fn once per dialect, as subtests "sqlite" and "postgres".
func Each(t *testing.T, fn func(t *testing.T, db *store.DB)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "z.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		fn(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		fn(t, Postgres(t))
	})
}

// Postgres returns a fresh PostgreSQL database, or skips the test when
// ZRNO_PG_DSN is not set.
func Postgres(t *testing.T) *store.DB {
	t.Helper()
	dsn := os.Getenv("ZRNO_PG_DSN")
	if dsn == "" {
		t.Skip("ZRNO_PG_DSN not set (run make test-pg)")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })

	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "zrno_test_" + hex.EncodeToString(b[:])
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)") })

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("ZRNO_PG_DSN must be a postgres:// URL: %v", err)
	}
	u.Path = "/" + name
	s, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(s, store.Postgres)
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // runs before the DROP (cleanups are LIFO)
	return db
}
