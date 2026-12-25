package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fixture(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "test.db")+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(schema + "INSERT INTO config VALUES('offset','0'),('motor','codex');")
	if err != nil {
		t.Fatal(err)
	}
	if err = initScheduler(db); err != nil {
		t.Fatal(err)
	}
	return db
}
func writeLog(t *testing.T, db *sql.DB, text string, commit bool) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "events")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = ingest(tx, f, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if commit {
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
}

const first = `{"channel":"DBOTDM","kind":"request","user":"UOWNER","ts":"1","text":"investiga"}`
const second = `{"channel":"DBOTDM","kind":"request","user":"UOWNER","ts":"2","thread_ts":"1","text":"complemento"}`

func TestLog(t *testing.T) {
	db := fixture(t)
	both := first + "\n" + second
	writeLog(t, db, both, false)
	var n, offset int
	read := func() {
		if err := db.QueryRow("SELECT count(*),(SELECT value FROM config WHERE key='offset') FROM jobs").Scan(&n, &offset); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if n != 0 || offset != 0 {
		t.Fatal("rollback incompleto")
	}
	writeLog(t, db, both, true)
	read()
	if n != 1 || offset != len(first)+1 {
		t.Fatal("linha parcial consumida")
	}
	writeLog(t, db, both+"\n", true)
	read()
	if n != 2 || offset != len(both)+1 {
		t.Fatal("rotação perdeu ou duplicou evento")
	}
}
func take(t *testing.T, db *sql.DB) *Job {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	j, err := claim(tx, 110)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return j
}
func TestSession(t *testing.T) {
	db := fixture(t)
	writeLog(t, db, first+"\n"+second+"\n", true)
	_, err := db.Exec(`INSERT INTO sessions VALUES('DBOTDM:1','claude','wrong','0'),('DBOTDM:1','codex','original','0.9');
 INSERT INTO job_runs(id,job_id,session_id,worker,started,heartbeat,stage) VALUES(8,1,'checkpoint',0,0,0,'test');UPDATE jobs SET error='review_resume' WHERE id=2;`)
	if err != nil {
		t.Fatal(err)
	}
	j := take(t, db)
	if j == nil || len(j.Events) != 1 || j.Session != "checkpoint" || j.Since != "0.9" {
		t.Fatalf("checkpoint ou agrupamento incorreto %v", j)
	}
	if take(t, db) != nil {
		t.Fatal("execução concorrente na mesma thread")
	}
	if _, err = db.Exec("UPDATE jobs SET status='done' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if j = take(t, db); j == nil || j.ID != 2 || j.Session != "original" {
		t.Fatal("sessão incorreta")
	}
}
func TestPauseAndLease(t *testing.T) {
	db := fixture(t)
	writeLog(t, db, first+"\n"+second+"\n", true)
	for _, q := range []string{"INSERT INTO engine_pauses VALUES('codex',120,1,0)", "DELETE FROM engine_pauses;INSERT INTO job_leases VALUES(1,'test',120,'test')"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
		if take(t, db) != nil {
			t.Fatal("bloqueio ignorado")
		}
	}
	if _, err := db.Exec("DELETE FROM job_leases"); err != nil {
		t.Fatal(err)
	}
	if j := take(t, db); j == nil || len(j.Events) != 2 {
		t.Fatal("agrupamento ausente")
	}
}
func TestReadOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "queue.db")
	db, err := sql.Open("sqlite3", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE jobs(id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	ro, err := openReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err = ro.Ping(); err != nil {
		t.Fatal(err)
	}
	if _, err = ro.Exec("INSERT INTO jobs VALUES(1)"); err == nil {
		t.Fatal("escrita permitida")
	}
}
