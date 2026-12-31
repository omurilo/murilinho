package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRoutineSurvivesFailures(t *testing.T) {
	db := fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		(Runtime{DB: db}).keep(ctx, "teste", time.Millisecond, func() error {
			if calls++; calls == 1 {
				var m map[string]int
				m["x"] = 1 // panics
			}
			if calls == 2 {
				return errors.New("falha")
			}
			return errRoutineDone
		})
	}()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("a rotina parou")
	}
	if calls != 3 {
		t.Fatal(calls)
	}
	if routineWait(time.Second, 0) != time.Second || routineWait(time.Millisecond, 1) != time.Second || routineWait(time.Millisecond, 50) != time.Minute || routineWait(6*time.Hour, 9) != 6*time.Hour {
		t.Fatal("espera")
	}
	for range 2 {
		if err := routineAlert(db, "teste"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if db.QueryRow("SELECT count(*) FROM jobs WHERE status='ready' AND kind='system_notice' AND response LIKE '%rotina teste%'").Scan(&n) != nil || n != 1 {
		t.Fatal("aviso", n)
	}
}

// A record that cannot be handled leaves the way free for the next one.
func TestBadRecordsLeaveTheQueue(t *testing.T) {
	db := fixture(t)
	state := func(id int) (s string) {
		var cause string
		if err := db.QueryRow("SELECT status,coalesce(error,'') FROM jobs WHERE id=?", id).Scan(&s, &cause); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(s + " " + cause)
	}
	add := func(id int, event, status string, response any) {
		if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,status,response,motor,created,updated,conversation,kind) VALUES(?,?,?,?,?,'codex',1,1,?,'request')", id, fmt.Sprint(id), event, status, response, fmt.Sprint(id)); err != nil {
			t.Fatal(err)
		}
	}
	good := `{"kind":"request","user":"UOWNER","channel":"DBOTDM","ts":"5","text":"oi"}`
	add(1, "isto não é JSON", "ready", "resposta")
	add(2, good, "ready", nil)
	add(3, good, "ready", "resposta")
	send := func(context.Context, SlackPost) (Receipt, error) { return Receipt{OK: true, TS: "9.1"}, nil }
	for range 3 {
		if _, err := deliverOne(context.Background(), db, send, time.Now); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[int]string{1: "needs_review delivery:invalid", 2: "needs_review delivery:invalid", 3: "done"} {
		if got := state(id); got != want {
			t.Error(id, got)
		}
	}
	add(4, "isto não é JSON", "pending", nil)
	add(5, good, "pending", nil)
	if _, err := db.Exec("UPDATE jobs SET input_events='[quebrado' WHERE id=5"); err != nil {
		t.Fatal(err)
	}
	add(6, good, "pending", nil)
	d := Dispatcher{DB: db, Clock: time.Now}
	var got *Job
	for range 3 {
		j, err := d.reserve()
		if err != nil {
			t.Fatal(err)
		}
		if j != nil {
			got = j
		}
	}
	if state(4) != "needs_review event:invalid" || state(5) != "needs_review event:invalid" || got == nil || got.ID != 6 {
		t.Fatal(state(4), state(5), got)
	}
	// A panic while the post is under way may have published it.
	add(7, good, "ready", "resposta")
	if _, err := deliverOne(context.Background(), db, func(context.Context, SlackPost) (Receipt, error) { panic("x") }, time.Now); err != nil || state(7) != "delivery_uncertain delivery:invalid" {
		t.Fatal(state(7), err)
	}
}

func TestServiceOutlivesBrokenRoutine(t *testing.T) {
	root := t.TempDir()
	db, err := openStore(root, true)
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
	done := make(chan error, 1)
	go func() { done <- (Runtime{Root: root, DB: db}).serve(ctx, false) }()
	time.Sleep(300 * time.Millisecond)
	if _, err = db.Exec("DROP TABLE parallel_jobs; DROP TABLE reminders"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatal("o serviço caiu", err)
	case <-time.After(2500 * time.Millisecond):
	}
	var port int
	if err = db.QueryRow("SELECT value FROM config WHERE key='monitor_port'").Scan(&port); err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("não encerrou")
	}
}

func TestFindEngine(t *testing.T) {
	dir := t.TempDir()
	prev := engineFolders
	defer func() { engineFolders = prev }()
	engineFolders = func() []string { return []string{filepath.Join(dir, "nada"), dir} }
	t.Setenv("PATH", "/usr/bin:/bin")
	var pe *ProviderError
	if err := findEngine("motor-teste"); !errors.As(err, &pe) || transportText("transport:"+pe.Reason) == "" {
		t.Fatal(err)
	}
	if _, _, _, err := runProviderCommand(context.Background(), ProviderRequest{Root: dir, Motor: "codex", Prompt: "x"}, []string{"motor-teste"}); !errors.As(err, &pe) || pe.Reason != causeNoEngine {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "motor-teste"), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := findEngine("motor-teste"); err != nil || os.Getenv("PATH") != "/usr/bin:/bin:"+dir {
		t.Fatal(err, os.Getenv("PATH"))
	}
}
