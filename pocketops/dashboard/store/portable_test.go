package store_test

import (
	"context"
	"errors"
	"testing"

	"pocketops/dashboard/store"
	"pocketops/dashboard/store/storetest"
)

// TestPortable runs the core on every dialect: migrations, placeholders,
// upserts and transactions must behave the same on SQLite and PostgreSQL.
func TestPortable(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		if len(db.BoxID) != 36 {
			t.Fatalf("box id %q", db.BoxID)
		}
		steps := []store.Migration{
			{
				SQLite:   `CREATE TABLE t (id TEXT PRIMARY KEY, n INTEGER NOT NULL, at INTEGER NOT NULL) STRICT`,
				Postgres: `CREATE TABLE t (id TEXT PRIMARY KEY, n BIGINT NOT NULL, at BIGINT NOT NULL)`,
			},
			{SQLite: `CREATE INDEX t_n ON t (n)`, Postgres: `CREATE INDEX t_n ON t (n)`},
		}
		for range 2 { // second run must be a no-op
			if err := db.Migrate("test", steps); err != nil {
				t.Fatal(err)
			}
		}

		up := `INSERT INTO t (id, n, at) VALUES (?, ?, ?) ON CONFLICT (id) DO UPDATE SET n = excluded.n`
		id := store.NewID()
		for _, n := range []int{1, 2} {
			if _, err := db.Exec(up, id, n, int64(1)<<40); err != nil { // > 32 bits
				t.Fatal(err)
			}
		}
		var n, at int64
		if err := db.QueryRow(`SELECT n, at FROM t WHERE id = ?`, id).Scan(&n, &at); err != nil {
			t.Fatal(err)
		}
		if n != 2 || at != 1<<40 {
			t.Fatalf("upsert: n=%d at=%d", n, at)
		}

		boom := errors.New("boom")
		err := db.Tx(context.Background(), func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO t (id, n, at) VALUES (?, ?, ?)`, store.NewID(), 9, 0); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatal(err)
		}
		var rows int
		if err := db.QueryRow(`SELECT COUNT(*) FROM t`).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("rollback: rows=%d err=%v", rows, err)
		}
	})
}
