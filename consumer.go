package main

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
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
		if err != nil || pid <= 0 || !markerOver(marker, pid) {
			f.Close()
			return nil, fmt.Errorf("execução anterior não confirmada como encerrada: processo %d, marcador %s", pid, filepath.Base(marker))
		}
		// Left behind, its number would one day belong to another program.
		if err = os.Remove(marker); err != nil && !os.IsNotExist(err) {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

// Run under the exclusive consumer lock, before admitting new jobs.
func recoverOutbox(db *sql.DB, now time.Time) error {
	_, err := db.Exec("UPDATE jobs SET status='delivery_uncertain',error='slack:unconfirmed',updated=? WHERE status='sending'", now.Unix())
	return err
}

// markerOver reports whether the process of a marker is gone. The system gives
// its number to other programs later: one that started after the marker was
// written is not the process it speaks of.
func markerOver(marker string, pid int) bool {
	if syscall.Kill(pid, 0) == syscall.ESRCH {
		return true
	}
	info, err := os.Stat(marker)
	if err != nil {
		return false
	}
	started, err := processStart(pid)
	return err == nil && started.After(info.ModTime().Add(2*time.Second))
}

func processStart(pid int) (time.Time, error) {
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return time.Time{}, err
	}
	return time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(string(out)), " "), time.Local)
}
