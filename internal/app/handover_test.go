package app

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/store"
	"murilinho/internal/upgrade"
)

func handoverStore(t *testing.T) (string, *sql.DB) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = initDB(db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT OR REPLACE INTO config VALUES('offset','0'),('monitor_port','0'),('motor','claude')"); err != nil {
		t.Fatal(err)
	}
	return root, db
}

func addRequest(t *testing.T, db *sql.DB, id int, status string) {
	t.Helper()
	e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": strconv.Itoa(id), "text": "pedido"}
	if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,status,motor,created,updated,conversation,kind) VALUES(?,?,?,?,'claude',1,1,?,'request')", id, event.Key(e), base.JSON(e), status, event.Conversation(e)); err != nil {
		t.Fatal(err)
	}
}

func jobIs(t *testing.T, db *sql.DB, id int) (status, cause, response string) {
	t.Helper()
	if err := db.QueryRow("SELECT status,coalesce(error,''),coalesce(response,'') FROM jobs WHERE id=?", id).Scan(&status, &cause, &response); err != nil {
		t.Fatal(err)
	}
	return
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal(what)
}

// The new version serves the queue while the old one finishes its request.
func TestHandoverKeepsRunningRequest(t *testing.T) {
	root, db := handoverStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	history := func(context.Context, Event, string) ([]Event, error) { return nil, nil }
	started, release := make(chan bool, 1), make(chan bool)
	old := Runtime{Root: root, DB: db, History: history, Execute: func(ctx context.Context, _ engine.Request) (string, string, map[string]int, error) {
		started <- true
		select {
		case <-release:
			return "s1", "feito pela antiga", nil, nil
		case <-ctx.Done():
			return "s1", "", nil, ctx.Err()
		}
	}}
	addRequest(t, db, 1, "pending")
	updates, oldDone, newDone := make(chan *upgrade.Replacement), make(chan error, 1), make(chan error, 1)
	activate := func(u *upgrade.Replacement) error {
		if _, err := livePID(root); err == nil {
			t.Error("a antiga ainda se apresenta como ativa")
		}
		db2, err := store.Open(root, false)
		if err != nil {
			return err
		}
		next := Runtime{Root: root, DB: db2, History: history, Execute: func(context.Context, engine.Request) (string, string, map[string]int, error) {
			return "s2", "feito pela nova", nil, nil
		}}
		go func() { defer db2.Close(); newDone <- next.serve(ctx, false) }()
		eventually(t, "a nova não subiu", func() bool { _, err := livePID(root); return err == nil })
		return nil
	}
	go func() { oldDone <- old.serveUntil(ctx, false, updates, activate) }()
	select {
	case <-started:
	case err := <-oldDone:
		t.Fatal(err)
	case <-time.After(15 * time.Second):
		t.Fatal("pedido não iniciou")
	}
	updates <- &upgrade.Replacement{Tag: "v9.9.9", Handover: true}
	eventually(t, "a nova não assumiu", func() bool { _, err := livePID(root); return err == nil && len(retiring(root)) == 1 })
	addRequest(t, db, 2, "pending")
	eventually(t, "a fila não andou", func() bool { _, _, r := jobIs(t, db, 2); return r == "feito pela nova" })
	if status, cause, _ := jobIs(t, db, 1); status != "running" || cause != "" {
		t.Fatal("pedido da antiga foi mexido", status, cause)
	}
	if text := retiringText(db, root); text != "Versão anterior terminando 1 pedido(s)" {
		t.Fatal(text)
	}
	close(release)
	select {
	case err := <-oldDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a antiga não encerrou")
	}
	if _, cause, response := jobIs(t, db, 1); response != "feito pela antiga" || cause == "restart_resume" {
		t.Fatal(cause, response)
	}
	if _, err := livePID(root); err != nil || len(retiring(root)) != 0 {
		t.Fatal("a saída da antiga afetou a nova", err)
	}
	eventually(t, "dono não removido", func() bool {
		var n int
		return db.QueryRow("SELECT count(*) FROM job_owners").Scan(&n) == nil && n == 0
	})
	cancel()
	<-newDone
}

// A version without handover, or an idle controller, is swapped as before.
func TestSwapWaitsWithoutHandover(t *testing.T) {
	root, db := handoverStore(t)
	release := make(chan bool)
	started := make(chan bool, 1)
	r := Runtime{Root: root, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }, Execute: func(context.Context, engine.Request) (string, string, map[string]int, error) {
		started <- true
		<-release
		return "s", "feito", nil, nil
	}}
	addRequest(t, db, 1, "pending")
	updates, done := make(chan *upgrade.Replacement), make(chan error, 1)
	go func() {
		done <- r.serveUntil(context.Background(), false, updates, func(*upgrade.Replacement) error { t.Error("troca antecipada"); return nil })
	}()
	<-started
	u := &upgrade.Replacement{Tag: "v0.0.1"}
	updates <- u
	select {
	case err := <-done:
		t.Fatal("não esperou", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != error(u) {
		t.Fatal(err)
	}
}

func TestReapOnlyDeadOwner(t *testing.T) {
	root, db := handoverStore(t)
	addRequest(t, db, 1, "running")
	addRequest(t, db, 2, "running")
	addRequest(t, db, 3, "done")
	mark, err := retire(root, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO job_runs(job_id,worker,started,heartbeat,stage) VALUES(1,0,1,1,'x')"); err != nil {
		t.Fatal(err)
	}
	r := Runtime{Root: root, DB: db}
	if err = recoverJobs(db); err != nil {
		t.Fatal(err)
	}
	if err = r.reapRetired(); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := jobIs(t, db, 1); status != "running" {
		t.Fatal("dono vivo ignorado", status)
	}
	// Request 2 finished and was claimed again: it is no longer the old one's.
	if _, err = db.Exec("UPDATE jobs SET status='pending',error='review_resume' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	d := Dispatcher{DB: db, Clock: time.Now}
	if j, err := d.reserve(); err != nil || j == nil || j.ID != 2 {
		t.Fatal(j, err)
	}
	mark.Close()
	if err = r.reapRetired(); err != nil {
		t.Fatal(err)
	}
	if status, cause, _ := jobIs(t, db, 1); status != "needs_review" || cause != "restart_resume" {
		t.Fatal(status, cause)
	}
	if status, _, _ := jobIs(t, db, 2); status != "running" {
		t.Fatal("pedido da nova interrompido", status)
	}
	var open int
	if err = db.QueryRow("SELECT count(*) FROM job_runs WHERE finished IS NULL").Scan(&open); err != nil || open != 0 {
		t.Fatal(open, err)
	}
	if base.Exists(retiringPath(root, os.Getpid())) {
		t.Fatal("marca antiga mantida")
	}
}

func TestConsumerAcceptsRetiringEngine(t *testing.T) {
	root, db := handoverStore(t)
	if err := os.WriteFile(engine.Marker(root, os.Getpid()), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if lock, err := acquireConsumer(root); err == nil {
		lock.Close()
		t.Fatal("motor sem dono vivo ignorado")
	}
	mark, err := retire(root, db)
	if err != nil {
		t.Fatal(err)
	}
	defer mark.Close()
	lock, err := acquireConsumer(root)
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
}

func TestHandoverProbe(t *testing.T) {
	for body, want := range map[string]bool{
		`echo v1.0.0 profile-1`: false,
		`echo handover-0`:       false,
		`[ "$1 $2" = "version handover" ] && echo handover-1`:         true,
		`[ "$1 $2" = "version handover" ] && echo handover-1; exit 3`: false,
	} {
		path := filepath.Join(t.TempDir(), "murilinho")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if got := upgrade.AcceptsHandover(context.Background(), path); got != want {
			t.Fatal(body, got)
		}
	}
}

// An engine left by a dead controller is ended. Any other process is not.
func TestOrphanEngine(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("depende de o órfão passar ao PID 1")
	}
	root := t.TempDir()
	spawn := func(name string) int {
		// The shell leaves at once, so the engine is reparented.
		cmd := exec.Command("perl", "-MPOSIX", "-e", `my $p=fork; if(!$p){POSIX::setpgid(0,0); close STDOUT; close STDERR; exec {"/bin/sleep"} $ARGV[0],"60"} print $p`, name)
		out, err := cmd.Output()
		pid, _ := strconv.Atoi(string(out))
		if err != nil || pid <= 1 {
			t.Fatal(string(out), err)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		return pid
	}
	const dead = 999999
	mark := func(pid int) {
		path := filepath.Join(root, fmt.Sprintf("engine.child.go-%d.of-%d.pid", pid, dead))
		if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	engine, other := spawn("claude"), spawn("editor")
	time.Sleep(200 * time.Millisecond)
	mark(engine)
	mark(other)
	eventually(t, "órfão não encerrado", func() bool { return orphans(root, dead) })
	if syscall.Kill(engine, 0) == nil {
		t.Fatal("motor órfão vivo")
	}
	if syscall.Kill(other, 0) != nil {
		t.Fatal("processo alheio encerrado")
	}
}

// TestHandoverHelper is the controller run by TestHandoverProcesses.
func TestHandoverHelper(t *testing.T) {
	role, root := os.Getenv("HANDOVER_ROLE"), os.Getenv("HANDOVER_ROOT")
	if role == "" {
		t.Skip("só roda como subprocesso")
	}
	db, err := store.Open(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	updates := make(chan *upgrade.Replacement)
	r := Runtime{Root: root, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	r.Execute = func(ctx context.Context, _ engine.Request) (string, string, map[string]int, error) {
		if role == "new" {
			return "s", "feito pela nova", nil, nil
		}
		go func() {
			for !base.Exists(filepath.Join(root, "swap")) {
				time.Sleep(20 * time.Millisecond)
			}
			path, err := upgrade.Stage(root, []byte(handoverScript("new", root)))
			data, _ := os.ReadFile(path)
			lock, lockErr := upgrade.Lock(root)
			if err == nil && lockErr == nil {
				updates <- &upgrade.Replacement{Path: path, Tag: "v9.9.9", Digest: upgrade.Digest(data), Lock: lock, Handover: upgrade.AcceptsHandover(ctx, path)}
			}
		}()
		for end := time.Now().Add(time.Minute); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
			if base.Exists(filepath.Join(root, "release")) {
				return "s", "feito pela antiga", nil, nil
			}
		}
		return "s", "", nil, ctx.Err()
	}
	if err = r.serveUntil(ctx, false, updates, r.updater().Activate); err != nil {
		t.Log(err)
	}
}

func handoverScript(role, root string) string {
	return fmt.Sprintf("#!/bin/sh\n[ \"$1 $2\" = \"version handover\" ] && { echo %s; exit; }\nHANDOVER_ROLE=%s HANDOVER_ROOT='%s' exec '%s' -test.run '^TestHandoverHelper$'\n", upgrade.HandoverFormat, role, root, os.Args[0])
}

// Two real processes: the swap itself, then the old one ending well, killed or stopped.
func TestHandoverProcesses(t *testing.T) {
	for _, end := range []string{"finish", "crash", "stop"} {
		t.Run(end, func(t *testing.T) {
			root, db := handoverStore(t)
			addRequest(t, db, 1, "pending")
			bin := filepath.Join(root, "murilinho")
			if err := os.WriteFile(bin, []byte(handoverScript("old", root)), 0700); err != nil {
				t.Fatal(err)
			}
			if err := launchDaemon(root, bin); err != nil {
				t.Fatal(err)
			}
			old, err := livePID(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = syscall.Kill(old, syscall.SIGKILL)
				if pid, err := livePID(root); err == nil {
					_ = syscall.Kill(pid, syscall.SIGTERM)
					eventually(t, "a nova não parou", func() bool { _, err := livePID(root); return err != nil })
				}
			})
			if err := os.WriteFile(filepath.Join(root, "swap"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			eventually(t, "sem troca", func() bool { pid, err := livePID(root); return err == nil && pid != old })
			addRequest(t, db, 2, "pending")
			eventually(t, "a fila não andou", func() bool { _, _, r := jobIs(t, db, 2); return r == "feito pela nova" })
			if status, _, _ := jobIs(t, db, 1); status != "running" || !retiringAlive(root, old) {
				t.Fatal("a antiga perdeu o pedido", status)
			}
			switch end {
			case "finish":
				if err := os.WriteFile(filepath.Join(root, "release"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				eventually(t, "sem resposta", func() bool { _, _, r := jobIs(t, db, 1); return r == "feito pela antiga" })
			case "crash":
				_ = syscall.Kill(old, syscall.SIGKILL)
				eventually(t, "queda ignorada", func() bool { s, c, _ := jobIs(t, db, 1); return s == "needs_review" && c == "restart_resume" })
			case "stop":
				_ = syscall.Kill(old, syscall.SIGTERM)
				eventually(t, "parada ignorada", func() bool { s, _, _ := jobIs(t, db, 1); return s == "needs_review" })
			}
			eventually(t, "a antiga não saiu", func() bool { return !retiringAlive(root, old) })
			if pid, err := livePID(root); err != nil || pid == old {
				t.Fatal("a nova caiu", err)
			}
		})
	}
}
