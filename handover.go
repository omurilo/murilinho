package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// During a version swap two controllers coexist. The new one owns Slack, the
// panel and the queue. The retiring one only finishes what it was running, and
// both talk through SQLite. Raise this number when a schema change would break
// a controller of the previous number: the swap then waits, as it used to.
const handoverFormat = "handover-1"

// acceptsHandover asks the staged binary. Older versions ignore the argument
// and answer only with their version, so a rollback to one of them waits.
func acceptsHandover(ctx context.Context, path string) bool {
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probe, path, "version", "handover").Output()
	return err == nil && strings.TrimSpace(string(out)) == handoverFormat
}

func retiringPath(root string, pid int) string {
	return filepath.Join(root, fmt.Sprintf("engine.retiring-%d.pid", pid))
}

// retire marks this process as finishing. The lock vanishes with the process,
// so a crash can never look like a controller still at work.
func retire(root string, db *sql.DB) (*os.File, error) {
	pid := os.Getpid()
	f, err := os.OpenFile(retiringPath(root, pid), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		// A job of an even older controller keeps its owner.
		_, err = db.Exec("INSERT OR IGNORE INTO job_owners SELECT id,? FROM jobs WHERE status='running'", pid)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func retiringAlive(root string, pid int) bool {
	f, err := os.Open(retiringPath(root, pid))
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == syscall.EWOULDBLOCK
}

// retiring lists the controllers still finishing work, and forgets dead ones.
func retiring(root string) []int {
	files, _ := filepath.Glob(filepath.Join(root, "engine.retiring-*.pid"))
	var out []int
	for _, path := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "engine.retiring-"), ".pid")
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 1 {
			continue
		}
		if retiringAlive(root, pid) {
			out = append(out, pid)
		} else {
			_ = os.Remove(path)
		}
	}
	return out
}

func childMarker(root string, pid int) string {
	return filepath.Join(root, fmt.Sprintf("engine.child.go-%d.of-%d.pid", pid, os.Getpid()))
}

// markerOwner is 0 for a marker written by a version without handover.
func markerOwner(path string) int {
	_, rest, ok := strings.Cut(strings.TrimSuffix(filepath.Base(path), ".pid"), ".of-")
	if !ok {
		return 0
	}
	pid, _ := strconv.Atoi(rest)
	return pid
}

// orphans ends the engines a retired controller left behind when it died, and
// reports whether all are gone. Only then may their requests be resumed.
func orphans(root string, owner int) bool {
	files, _ := filepath.Glob(filepath.Join(root, fmt.Sprintf("engine.child.go-*.of-%d.pid", owner)))
	gone := true
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			gone = false
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 1 {
			gone = false
			continue
		}
		if syscall.Kill(pid, 0) == syscall.ESRCH || !abandonedEngine(pid) {
			_ = os.Remove(path)
			continue
		}
		gone = false
		sig := syscall.SIGTERM
		if info, err := os.Stat(path); err == nil && info.Mode().Perm() == 0400 {
			sig = syscall.SIGKILL // already asked once
		}
		_ = syscall.Kill(-pid, sig)
		_ = os.Chmod(path, 0400)
	}
	return gone
}

// abandonedEngine guards against a reused PID: an engine of ours leads its own
// process group, and once its controller is dead it belongs to PID 1. On Linux
// the user's systemd adopts it instead, when there is one.
func abandonedEngine(pid int) bool {
	if group, err := syscall.Getpgid(pid); err != nil || group != pid {
		return false
	}
	out, err := exec.Command("ps", "-o", "ppid=,command=", "-p", strconv.Itoa(pid)).Output()
	f := strings.Fields(string(out))
	return err == nil && len(f) > 1 && panelIn(filepath.Base(f[1]), "claude", "codex") && adopted(f[0])
}

func adopted(parent string) bool {
	if parent == "1" || runtime.GOOS != "linux" {
		return parent == "1"
	}
	out, err := exec.Command("ps", "-o", "comm=", "-p", parent).Output()
	return err == nil && strings.TrimSpace(string(out)) == "systemd"
}

// reapRetired sends to review what a retired controller could not finish.
func (r Runtime) reapRetired() error {
	rows, err := r.DB.Query("SELECT DISTINCT pid FROM job_owners")
	if err != nil {
		return err
	}
	defer rows.Close()
	var pids []int
	for rows.Next() {
		var pid int
		if err = rows.Scan(&pid); err != nil {
			return err
		}
		pids = append(pids, pid)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, pid := range pids {
		if retiringAlive(r.Root, pid) || !orphans(r.Root, pid) {
			continue
		}
		err = transaction(r.DB, func(tx *sql.Tx) error {
			if err := interruptJobs(tx, "id IN (SELECT job_id FROM job_owners WHERE pid="+strconv.Itoa(pid)+")"); err != nil {
				return err
			}
			_, err := tx.Exec("DELETE FROM job_owners WHERE pid=?", pid)
			return err
		})
		if err != nil {
			return err
		}
	}
	retiring(r.Root)
	return nil
}

func retiringText(db *sql.DB, root string) string {
	pids := retiring(root)
	if len(pids) == 0 {
		return ""
	}
	var n int
	if db.QueryRow("SELECT count(*) FROM job_owners o JOIN jobs j ON j.id=o.job_id WHERE j.status='running'").Scan(&n) != nil {
		return "Versão anterior encerrando"
	}
	return fmt.Sprintf("Versão anterior terminando %d pedido(s)", n)
}
