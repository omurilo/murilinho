package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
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

func TestCrashDuringDelivery(t *testing.T) {
	db := deliveryDB(t, botDM)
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
