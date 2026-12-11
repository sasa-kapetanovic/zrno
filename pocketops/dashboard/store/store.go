// Package store is zrno's storage core: one SQL database shared by all
// modules. On the box it is SQLite (one file, works offline); the SQL is
// kept portable so a central PostgreSQL server can take the same data later.
//
// Rules that keep it PostgreSQL-compatible:
//   - write queries with "?" placeholders; Exec/Query/QueryRow rebind them
//     to $1, $2 … when the dialect is PostgreSQL
//   - IDs are text UUIDs, unique across boxes (NewID, HashID), never
//     auto-increment numbers
//   - time is INTEGER unix seconds, booleans are INTEGER 0/1
//   - upserts use INSERT … ON CONFLICT (…) DO UPDATE (both support it)
//   - no JSON/date SQL functions in queries; do that in Go
//   - only migrations (CREATE TABLE …) are written per dialect
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure Go, no cgo: cross-compiles for ARMv6
)

type Dialect int

const (
	SQLite Dialect = iota
	Postgres
)

type DB struct {
	sql     *sql.DB
	Dialect Dialect
	BoxID   string // this box's id, stored in zrno_meta on first start
}

// OpenSQLite opens (creating if needed) the database file.
func OpenSQLite(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	dsn := "file:" + path +
		"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	s, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	s.SetMaxOpenConns(1) // one writer is plenty on a Pi, and avoids SQLITE_BUSY
	db := &DB{sql: s, Dialect: SQLite}
	if err := db.init(); err != nil {
		s.Close()
		return nil, err
	}
	return db, nil
}

// Open wraps a database the caller already opened with its own driver
// (PostgreSQL via pgx on a central server, or in tests). The box binary
// only links SQLite; the PostgreSQL driver is imported where it is used.
func Open(s *sql.DB, dialect Dialect) (*DB, error) {
	db := &DB{sql: s, Dialect: dialect}
	if err := db.init(); err != nil {
		return nil, err
	}
	return db, nil
}

func (d *DB) Close() error { return d.sql.Close() }

func (d *DB) init() error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS zrno_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS zrno_migrations (
			module TEXT NOT NULL, version INTEGER NOT NULL, applied INTEGER NOT NULL,
			PRIMARY KEY (module, version))`,
	} {
		if _, err := d.sql.Exec(q); err != nil {
			return err
		}
	}
	err := d.QueryRow(`SELECT value FROM zrno_meta WHERE key = ?`, "box_id").Scan(&d.BoxID)
	if err == sql.ErrNoRows {
		d.BoxID = NewID()
		_, err = d.Exec(`INSERT INTO zrno_meta (key, value) VALUES (?, ?)`, "box_id", d.BoxID)
	}
	return err
}

// Migration is one schema step of a module, per dialect.
type Migration struct {
	SQLite   string
	Postgres string
}

// Migrate applies the module's not-yet-applied steps, in order, each in a
// transaction. Steps are append-only: never edit one that has shipped.
func (d *DB) Migrate(module string, steps []Migration) error {
	var have int
	if err := d.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM zrno_migrations WHERE module = ?`, module).Scan(&have); err != nil {
		return err
	}
	for v := have + 1; v <= len(steps); v++ {
		q := steps[v-1].SQLite
		if d.Dialect == Postgres {
			q = steps[v-1].Postgres
		}
		tx, err := d.sql.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(q); err != nil {
			tx.Rollback()
			return fmt.Errorf("%s migration %d: %w", module, v, err)
		}
		if _, err := tx.Exec(d.Rebind(`INSERT INTO zrno_migrations (module, version, applied) VALUES (?, ?, ?)`),
			module, v, time.Now().Unix()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// --- portable query helpers -----------------------------------------------------

// Rebind turns "?" placeholders into "$1, $2 …" for PostgreSQL.
func (d *DB) Rebind(q string) string {
	if d.Dialect != Postgres {
		return q
	}
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (d *DB) Exec(q string, args ...any) (sql.Result, error) { return d.sql.Exec(d.Rebind(q), args...) }
func (d *DB) Query(q string, args ...any) (*sql.Rows, error) {
	return d.sql.Query(d.Rebind(q), args...)
}
func (d *DB) QueryRow(q string, args ...any) *sql.Row { return d.sql.QueryRow(d.Rebind(q), args...) }

// Tx runs fn in a transaction; the Tx rebinds like DB.
func (d *DB) Tx(ctx context.Context, fn func(tx *Tx) error) error {
	t, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(&Tx{t, d}); err != nil {
		t.Rollback()
		return err
	}
	return t.Commit()
}

type Tx struct {
	tx *sql.Tx
	db *DB
}

func (t *Tx) Exec(q string, args ...any) (sql.Result, error) {
	return t.tx.Exec(t.db.Rebind(q), args...)
}
func (t *Tx) Query(q string, args ...any) (*sql.Rows, error) {
	return t.tx.Query(t.db.Rebind(q), args...)
}
func (t *Tx) QueryRow(q string, args ...any) *sql.Row { return t.tx.QueryRow(t.db.Rebind(q), args...) }

// --- ids --------------------------------------------------------------------

// NewID returns a random, time-ordered UUIDv7: unique across boxes and
// index-friendly in PostgreSQL. Use it for events: scans, findings …
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	ms := uint64(time.Now().UnixMilli())
	binary.BigEndian.PutUint16(b[0:2], uint16(ms>>32))
	binary.BigEndian.PutUint32(b[2:6], uint32(ms))
	b[6] = b[6]&0x0f | 0x70 // version 7
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	return fmtUUID(b)
}

// HashID returns a deterministic UUID (version 8) from its parts. Use it
// for things that exist in the real world (a network, a device on it), so
// two boxes that see the same thing produce the same id and their data
// merges naturally on a central server.
func HashID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = b[6]&0x0f | 0x80 // version 8 (custom)
	b[8] = b[8]&0x3f | 0x80
	return fmtUUID(b)
}

func fmtUUID(b [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
