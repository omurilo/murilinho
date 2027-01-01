// Package store opens the SQLite database of the profile, keeps its schema and
// copies, and reads rows. What the tables mean is decided by who uses them.
package store

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Open opens the database of a profile.
func Open(root string, create bool) (*sql.DB, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	mode := "rw"
	if create {
		mode = "rwc"
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(root, "engine.sqlite3"), RawQuery: "mode=" + mode + "&_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(12)
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// OpenReadOnly opens a database that is never changed.
func OpenReadOnly(path string) (*sql.DB, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&_pragma=busy_timeout(3000)&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", u.String())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

// Tx commits only when fn succeeds.
func Tx(db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Query is a database or a transaction.
type Query interface {
	QueryRow(string, ...any) *sql.Row
}

// Now is the time as the tables keep it, in seconds.
func Now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// Conf reads a choice of this installation.
func Conf(tx *sql.Tx, k, def string) string {
	var s string
	if tx.QueryRow("SELECT value FROM config WHERE key=?", k).Scan(&s) != nil {
		return def
	}
	return s
}
