package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"strconv"
	"time"
)

//go:embed schema.sql
var Schema string

// migrations are applied once each, in order. Never edit one already released:
// add another. Item 1 is the base in schema.sql, which is safe to repeat.
var migrations = []string{
	"",
	`CREATE INDEX IF NOT EXISTS execution_payloads_updated ON execution_payloads(updated);
CREATE INDEX IF NOT EXISTS progress_at ON progress(at);`,
	`CREATE TABLE IF NOT EXISTS works(
 id INTEGER PRIMARY KEY, conversation TEXT NOT NULL, requester TEXT NOT NULL, specialist TEXT NOT NULL, title TEXT NOT NULL,
 parent INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, plan TEXT NOT NULL DEFAULT '{}', plan_state TEXT NOT NULL DEFAULT '',
 note TEXT NOT NULL DEFAULT '', job_id INTEGER NOT NULL, touched INTEGER NOT NULL, created REAL NOT NULL, updated REAL NOT NULL);
CREATE INDEX IF NOT EXISTS works_thread ON works(conversation,requester,status,id);
CREATE TABLE IF NOT EXISTS work_phases(
 work_id INTEGER NOT NULL, pos INTEGER NOT NULL, name TEXT NOT NULL, title TEXT NOT NULL, exit TEXT NOT NULL, proof TEXT NOT NULL,
 state TEXT NOT NULL, evidence TEXT NOT NULL DEFAULT '', checked INTEGER NOT NULL DEFAULT 0, job_id INTEGER NOT NULL,
 started REAL NOT NULL DEFAULT 0, finished REAL NOT NULL DEFAULT 0, rounds INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(work_id,pos));
CREATE TABLE IF NOT EXISTS work_events(
 id INTEGER PRIMARY KEY, work_id INTEGER NOT NULL, job_id INTEGER NOT NULL, at REAL NOT NULL, kind TEXT NOT NULL, text TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS work_events_work ON work_events(work_id,id);`,
	`CREATE INDEX IF NOT EXISTS job_runs_job ON job_runs(job_id);
CREATE INDEX IF NOT EXISTS task_authorizations_job ON task_authorizations(job_id);
CREATE INDEX IF NOT EXISTS review_audit_job ON review_audit(job_id);
CREATE INDEX IF NOT EXISTS gate_decisions_at ON gate_decisions(at);`,
	`CREATE TABLE IF NOT EXISTS room_messages(
 ts TEXT PRIMARY KEY, thread TEXT NOT NULL, author TEXT NOT NULL, text TEXT NOT NULL, blocks TEXT NOT NULL DEFAULT '[]',
 file INTEGER NOT NULL DEFAULT 0, client TEXT, created REAL NOT NULL, updated REAL NOT NULL);
CREATE INDEX IF NOT EXISTS room_messages_thread ON room_messages(thread,ts);
CREATE UNIQUE INDEX IF NOT EXISTS room_messages_client ON room_messages(client) WHERE client IS NOT NULL;
CREATE TABLE IF NOT EXISTS room_sessions(digest TEXT PRIMARY KEY, expires REAL NOT NULL);`,
	`CREATE TABLE IF NOT EXISTS room_files(
 id TEXT PRIMARY KEY, ts TEXT NOT NULL, name TEXT NOT NULL, mime TEXT NOT NULL, size INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS room_files_ts ON room_files(ts);
CREATE TABLE IF NOT EXISTS room_threads(
 thread TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', pinned INTEGER NOT NULL DEFAULT 0, archived TEXT NOT NULL DEFAULT '');`,
}

// schemaFloor is the oldest schema number a controller must know to use this
// database. Raise it, together with handoverFormat, only for a change that an
// older version would misread. Otherwise a rollback keeps working.
const schemaFloor = 0

func schemaVersion(q Query) (v int, err error) {
	return v, q.QueryRow("PRAGMA user_version").Scan(&v)
}

// Migrate brings the database to this version.
func Migrate(db *sql.DB) error { return migrate(db, migrations) }

// migrate brings the database to this version. A database with history is
// copied first, so a failure never leaves the owner without the previous one.
func migrate(db *sql.DB, steps []string) error {
	v, err := schemaVersion(db)
	if err != nil {
		return err
	}
	var known bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='jobs')").Scan(&known); err != nil {
		return err
	}
	if known {
		var floor int
		_ = db.QueryRow("SELECT CAST(value AS INTEGER) FROM config WHERE key='schema_floor'").Scan(&floor)
		if floor > len(steps) {
			return fmt.Errorf("o banco é de uma versão mais nova (esquema %d). Atualize o Murilinho", v)
		}
	}
	if v < len(steps) && known {
		var history bool
		if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM jobs)").Scan(&history); err != nil {
			return err
		}
		if history {
			if _, err = backupDB(context.Background(), db, fmt.Sprintf("antes-esquema-%d-%s", len(steps), time.Now().Format("20060102-150405"))); err != nil {
				return fmt.Errorf("cópia antes da migração: %w", err)
			}
		}
	}
	if _, err = db.Exec(Schema); err != nil {
		return err
	}
	for ; v < len(steps); v++ {
		err = Tx(db, func(tx *sql.Tx) error {
			// Another process may have applied it meanwhile.
			at, err := schemaVersion(tx)
			if err != nil || at > v {
				return err
			}
			if steps[v] != "" {
				if _, err = tx.Exec(steps[v]); err != nil {
					return err
				}
			}
			_, err = tx.Exec("PRAGMA user_version=" + strconv.Itoa(v+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("migração %d: %w", v+1, err)
		}
	}
	_, err = db.Exec("INSERT INTO config VALUES('schema_floor',?) ON CONFLICT(key) DO UPDATE SET value=max(CAST(value AS INTEGER),CAST(excluded.value AS INTEGER))", schemaFloor)
	return err
}
