package app

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

func TestDaemonOwnership(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "remote.enabled"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = initDB(db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO config VALUES('offset','0'),('monitor_port','0')"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := Runtime{Root: root, DB: db}
	done := make(chan error, 1)
	go func() { done <- r.serve(ctx, false) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatal(err)
		default:
		}
		if pid, err := livePID(root); err == nil && pid == os.Getpid() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("startup timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if lock, err := acquireConsumer(root); err == nil {
		lock.Close()
		t.Fatal("duplicate consumer")
	}
	if err := startDaemon(root); err != nil || base.Exists(filepath.Join(root, "remote.sock")) {
		t.Fatal("automatic tunnel", err)
	}
	var port int
	if err = db.QueryRow("SELECT value FROM config WHERE key='monitor_port'").Scan(&port); err != nil {
		t.Fatal(err)
	}
	client := http.Client{Timeout: time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if err = operatorReport(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil && err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown timeout")
	}
	if err := os.WriteFile(filepath.Join(root, "go-engine.pid"), []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := livePID(root); err == nil {
		t.Fatal("stale pid")
	}
}
