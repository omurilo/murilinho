package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
)

func TestExclusiveConsumer(t *testing.T) {
	root := t.TempDir()
	first, err := acquireConsumer(root)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := acquireConsumer(root); err == nil {
		second.Close()
		t.Fatal("segundo consumidor admitido")
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := acquireConsumer(root)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
	if err = os.WriteFile(filepath.Join(root, "engine.child0.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if another, err := acquireConsumer(root); err == nil {
		another.Close()
		t.Fatal("processo ativo ignorado")
	}
}

// The number of a dead run may already belong to another program. Only the run
// that the marker speaks of holds the start.
func TestOldMarkers(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-72 * time.Hour)
	mark := func(name string, pid int, at time.Time) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return path
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	reused, dead := mark("engine.child.go-1.pid", os.Getpid(), old), mark("engine.child.go-2.pid", gone.Process.Pid, old)
	f, err := acquireConsumer(root)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if base.Exists(reused) || base.Exists(dead) {
		t.Fatal("left behind")
	}
	live := mark("engine.child.go-3.pid", os.Getpid(), time.Now())
	if f, err := acquireConsumer(root); err == nil {
		f.Close()
		t.Fatal("ignored a live run")
	} else if !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) || !base.Exists(live) {
		t.Fatal(err)
	}
}

func TestCrashDuringDelivery(t *testing.T) {
	db := deliveryDB(t, event.BotDM)
	if _, err := db.Exec("UPDATE jobs SET status='sending'"); err != nil {
		t.Fatal(err)
	}
	if err := recoverOutbox(db, time.Now()); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRow("SELECT status FROM jobs").Scan(&status); err != nil || status != "delivery_uncertain" {
		t.Fatal(status, err)
	}
}
