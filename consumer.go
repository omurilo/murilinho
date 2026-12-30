package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Hold this descriptor across the entire dispatcher lifetime, including drain.
func acquireConsumer(root string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(root, "consumer.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("consumidor indisponível: %w", err)
	}
	markers, err := filepath.Glob(filepath.Join(root, "engine.child*.pid"))
	if err != nil {
		f.Close()
		return nil, err
	}
	for _, marker := range markers {
		// The previous version may still be finishing its own requests.
		if owner := markerOwner(marker); owner > 0 && retiringAlive(root, owner) {
			continue
		}
		b, err := os.ReadFile(marker)
		if err != nil {
			f.Close()
			return nil, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 0 || syscall.Kill(pid, 0) != syscall.ESRCH {
			f.Close()
			return nil, fmt.Errorf("execução anterior não confirmada como encerrada")
		}
	}
	return f, nil
}

// Run under the exclusive consumer lock, before admitting new jobs.
func recoverOutbox(db *sql.DB, now time.Time) error {
	_, err := db.Exec("UPDATE jobs SET status='delivery_uncertain',error='slack:unconfirmed',updated=? WHERE status='sending'", now.Unix())
	return err
}
