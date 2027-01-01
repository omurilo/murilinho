package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The database holds the queue, the decisions and the audit. A copy is made
// once a day, checked, and only then old details are removed.
const (
	backupKeep    = 7
	backupEvery   = 24 * time.Hour
	backupPrefix  = "engine-"
	retentionDays = 30 // commands and outputs of finished requests
	progressDays  = 90 // the lines of the panel
	upkeepBatch   = 500
)

func databasePath(db *sql.DB) (path string, err error) {
	err = db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path)
	if err == nil && path == "" {
		err = errors.New("banco sem arquivo")
	}
	return path, err
}

// backupDir is the folder chosen in this installation, or one in the profile.
// A chosen folder must exist: a missing disk is an error, not a new folder.
func backupDir(db *sql.DB) (string, error) {
	var dir string
	if err := db.QueryRow("SELECT value FROM config WHERE key='backup_dir'").Scan(&dir); err == nil && dir != "" {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return "", errors.New("pasta de backup indisponível: " + dir)
		}
		return dir, nil
	}
	file, err := databasePath(db)
	if err != nil {
		return "", err
	}
	dir = filepath.Join(filepath.Dir(file), "backups", "banco")
	return dir, os.MkdirAll(dir, 0700)
}

// backupDB writes a consistent copy while the service works, checks it and only
// then gives it its name.
func backupDB(ctx context.Context, db *sql.DB, name string) (string, error) {
	dir, err := backupDir(db)
	if err != nil {
		return "", err
	}
	file, err := databasePath(db)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	var fs syscall.Statfs_t
	if err = syscall.Statfs(dir, &fs); err != nil {
		return "", err
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize) < uint64(info.Size())+512<<20 {
		return "", errors.New("espaço insuficiente para o backup")
	}
	part, final := filepath.Join(dir, "."+name+".parcial"), filepath.Join(dir, name+".sqlite3")
	_ = os.Remove(part)
	defer os.Remove(part)
	// The file is created first so that it is private from the start.
	f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	f.Close()
	if _, err = db.ExecContext(ctx, "VACUUM INTO ?", part); err != nil {
		return "", err
	}
	if err = checkCopy(part); err != nil {
		return "", err
	}
	return final, os.Rename(part, final)
}

func checkCopy(path string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)"}
	copied, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer copied.Close()
	var result string
	if err = copied.QueryRow("PRAGMA quick_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("a cópia do banco não passou na verificação")
	}
	return nil
}

// dailyCopies lists only the files this routine made, oldest first.
func dailyCopies(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, backupPrefix+"[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9][0-9][0-9].sqlite3"))
	slices.Sort(files)
	return files
}

func dailyBackup(ctx context.Context, db *sql.DB, now time.Time) (string, error) {
	path, err := backupDB(ctx, db, backupPrefix+now.Format("20060102-150405"))
	if err != nil {
		return "", err
	}
	if _, err = db.Exec("INSERT OR REPLACE INTO config VALUES('backup_at',?)", float64(now.Unix())); err != nil {
		return "", err
	}
	files := dailyCopies(filepath.Dir(path))
	for len(files) > backupKeep {
		if err = os.Remove(files[0]); err != nil {
			return path, err
		}
		files = files[1:]
	}
	return path, nil
}

func retention(q Query) int {
	days := retentionDays
	_ = q.QueryRow("SELECT CAST(value AS INTEGER) FROM config WHERE key='retention_days'").Scan(&days)
	return days
}

// trim removes old details in small steps, so the queue never waits long. The
// request, its answer, its steps and every approval stay.
func trim(ctx context.Context, db *sql.DB, now time.Time) (removed int64, err error) {
	days := retention(db)
	if days <= 0 {
		return 0, nil
	}
	const over = " AND job_id NOT IN (SELECT id FROM jobs WHERE status NOT IN ('done','failed','ignored','batched')) LIMIT ?)"
	for _, t := range []struct {
		query string
		days  int
	}{
		{"DELETE FROM execution_payloads WHERE rowid IN (SELECT rowid FROM execution_payloads WHERE updated<?" + over, days},
		{"DELETE FROM progress WHERE id IN (SELECT id FROM progress WHERE at<?" + over, max(days, progressDays)},
	} {
		for ctx.Err() == nil {
			res, err := db.ExecContext(ctx, t.query, now.AddDate(0, 0, -t.days).Unix(), upkeepBatch)
			if err != nil {
				return removed, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return removed, err
			}
			removed += n
			if n < upkeepBatch {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return removed, nil
}

// upkeep makes the daily copy and then removes old details.
func Upkeep(ctx context.Context, db *sql.DB, now time.Time) error {
	var last float64
	_ = db.QueryRow("SELECT CAST(value AS REAL) FROM config WHERE key='backup_at'").Scan(&last)
	if since := now.Sub(time.Unix(int64(last), 0)); since >= 0 && since < backupEvery {
		return nil
	}
	if _, err := dailyBackup(ctx, db, now); err != nil {
		return err
	}
	_, err := trim(ctx, db, now)
	return err
}

// BackupCommand serves the terminal: backup, backup status, backup dir PASTA
// and backup keep DIAS.
func BackupCommand(ctx context.Context, db *sql.DB, args []string) (string, error) {
	usage := errors.New("use backup, backup status, backup dir PASTA|padrão ou backup keep DIAS")
	switch {
	case len(args) == 0:
		path, err := dailyBackup(ctx, db, time.Now())
		return "Backup verificado em " + path, err
	case args[0] == "dir" && len(args) == 2:
		dir := ""
		if args[1] != "padrão" && args[1] != "default" {
			if info, err := os.Stat(args[1]); err != nil || !info.IsDir() || !filepath.IsAbs(args[1]) {
				return "", errors.New("informe o caminho completo de uma pasta que existe")
			}
			dir = filepath.Clean(args[1])
		}
		if _, err := db.Exec("INSERT OR REPLACE INTO config VALUES('backup_dir',?)", dir); err != nil {
			return "", err
		}
	case args[0] == "keep" && len(args) == 2:
		days, err := strconv.Atoi(args[1])
		if err != nil || days < 0 || days > 3650 {
			return "", errors.New("use de 0 a 3650 dias. Zero guarda tudo")
		}
		if _, err = db.Exec("INSERT OR REPLACE INTO config VALUES('retention_days',?)", days); err != nil {
			return "", err
		}
	case args[0] != "status" || len(args) != 1:
		return "", usage
	}
	dir, err := backupDir(db)
	if err != nil {
		return "", err
	}
	files := dailyCopies(dir)
	last := "nenhuma cópia ainda"
	if len(files) > 0 {
		last = fmt.Sprintf("%d cópias, a última é %s", len(files), filepath.Base(files[len(files)-1]))
	}
	keep := "comandos e saídas guardados para sempre"
	if days := retention(db); days > 0 {
		keep = fmt.Sprintf("comandos e saídas guardados por %d dias", days)
	}
	return strings.Join([]string{"Pasta: " + dir, "Backup diário: " + last, "Histórico: " + keep}, "\n"), nil
}
