package app

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

func upkeepFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	root := t.TempDir()
	db, err := openStore(root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, root
}

func upkeepCount(t *testing.T, db *sql.DB, query string) (n int) {
	t.Helper()
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigrate(t *testing.T) {
	db, root := upkeepFixture(t)
	copies := func() int {
		files, _ := filepath.Glob(filepath.Join(root, "backups", "banco", "*.sqlite3"))
		return len(files)
	}
	// A database from before the numbers, with history.
	if _, err := db.Exec(schema + "INSERT INTO jobs(id,event_key,event,status,created,updated) VALUES(1,'a','{}','done',1,1)"); err != nil {
		t.Fatal(err)
	}
	if err := initDB(db); err != nil {
		t.Fatal(err)
	}
	if v, err := schemaVersion(db); err != nil || v != len(migrations) || copies() != 1 {
		t.Fatal(v, err, copies())
	}
	if err := initDB(db); err != nil || copies() != 1 {
		t.Fatal("repetida", err, copies())
	}
	// A broken step leaves its number and its changes out.
	bad := append(append([]string{}, migrations...), "ALTER TABLE jobs ADD COLUMN nova TEXT; SELECT * FROM inexistente")
	time.Sleep(1100 * time.Millisecond) // the name of the copy has seconds
	if err := migrate(db, bad); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("migração %d", len(bad))) {
		t.Fatal(err)
	}
	if v, _ := schemaVersion(db); v != len(migrations) || upkeepCount(t, db, "SELECT count(*) FROM pragma_table_info('jobs') WHERE name='nova'") != 0 || upkeepCount(t, db, "SELECT count(*) FROM jobs") != 1 {
		t.Fatal("meia migração", v)
	}
	if _, err := db.Exec("UPDATE config SET value='99' WHERE key='schema_floor'"); err != nil {
		t.Fatal(err)
	}
	if err := initDB(db); err == nil || !strings.Contains(err.Error(), "mais nova") {
		t.Fatal(err)
	}
}

func TestBackupAndRetention(t *testing.T) {
	db, root := upkeepFixture(t)
	if err := initDB(db); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old, recent := now.AddDate(0, 0, -31).Unix(), now.Unix()
	for id, status := range map[int]string{1: "done", 2: "needs_review", 3: "done"} {
		at := old
		if id == 3 {
			at = recent
		}
		if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,status,response,created,updated) VALUES(?1,?1,'{}',?2,'resposta',?3,?3); INSERT INTO execution_payloads(run_id,provider_id,job_id,input_text,updated) VALUES(?1,'a',?1,'ls',?3); INSERT INTO progress(job_id,at,kind,label) VALUES(?1,?3,'tool','x')", id, status, at); err != nil {
			t.Fatal(err)
		}
	}
	r, ctx := Runtime{Root: root, DB: db}, context.Background()
	if err := r.upkeep(ctx, now); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "backups", "banco")
	files := dailyCopies(dir)
	if len(files) != 1 {
		t.Fatal(files)
	}
	if info, err := os.Stat(files[0]); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	copied, err := openReadOnly(files[0])
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	if upkeepCount(t, copied, "SELECT count(*) FROM execution_payloads") != 3 {
		t.Fatal("a cópia vem antes da limpeza")
	}
	// Only the old details of a finished request leave.
	if upkeepCount(t, db, "SELECT count(*) FROM execution_payloads") != 2 || upkeepCount(t, db, "SELECT count(*) FROM execution_payloads WHERE job_id=1") != 0 || upkeepCount(t, db, "SELECT count(*) FROM progress") != 3 || upkeepCount(t, db, "SELECT count(*) FROM jobs WHERE response='resposta'") != 3 {
		t.Fatal("retenção")
	}
	if err = r.upkeep(ctx, now.Add(time.Hour)); err != nil || len(dailyCopies(dir)) != 1 {
		t.Fatal("uma cópia por dia", err)
	}
	other := filepath.Join(dir, "minha-copia.sqlite3")
	if err = os.WriteFile(other, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 9; i++ {
		if err = r.upkeep(ctx, now.Add(time.Duration(i)*25*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if len(dailyCopies(dir)) != backupKeep || !base.Exists(other) {
		t.Fatal("rodízio", dailyCopies(dir))
	}
	if _, err = backupCommand(ctx, db, []string{"dir", filepath.Join(root, "nao-existe")}); err == nil {
		t.Fatal("pasta inexistente")
	}
	disk := t.TempDir()
	if reply, err := backupCommand(ctx, db, []string{"dir", disk}); err != nil || !strings.Contains(reply, disk) {
		t.Fatal(reply, err)
	}
	if err = os.Remove(disk); err != nil {
		t.Fatal(err)
	}
	if err = r.upkeep(ctx, now.AddDate(1, 0, 0)); err == nil || base.Exists(disk) {
		t.Fatal("disco ausente deve falhar", err)
	}
}
