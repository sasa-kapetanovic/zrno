package store

import (
	"path/filepath"
	"testing"
)

func TestRebind(t *testing.T) {
	d := &DB{Dialect: Postgres}
	if got := d.Rebind("a = ? AND b = ?"); got != "a = $1 AND b = $2" {
		t.Fatal(got)
	}
	d.Dialect = SQLite
	if got := d.Rebind("a = ?"); got != "a = ?" {
		t.Fatal(got)
	}
}

func TestIDs(t *testing.T) {
	a, b := NewID(), NewID()
	if a == b || len(a) != 36 || a[14] != '7' {
		t.Fatalf("NewID %s %s", a, b)
	}
	if HashID("x", "y") != HashID("x", "y") || HashID("x", "y") == HashID("xy") {
		t.Fatal("HashID must be deterministic and separate parts")
	}
}

func TestOpenMigrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "z.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	steps := []Migration{
		{SQLite: `CREATE TABLE t (id TEXT PRIMARY KEY, n INTEGER NOT NULL) STRICT`},
		{SQLite: `CREATE INDEX t_n ON t (n)`},
	}
	if err := db.Migrate("test", steps); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate("test", steps); err != nil { // idempotent
		t.Fatal(err)
	}
	box := db.BoxID
	db.Close()

	db, err = OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if db.BoxID != box {
		t.Fatal("box id must persist")
	}
	if _, err := db.Exec(`INSERT INTO t (id, n) VALUES (?, ?) ON CONFLICT (id) DO UPDATE SET n = excluded.n`, "a", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO t (id, n) VALUES (?, ?)`, "b", "not a number"); err == nil {
		t.Fatal("STRICT table must reject text in INTEGER column")
	}
}
