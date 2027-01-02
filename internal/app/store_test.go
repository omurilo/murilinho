package app

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/panel"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// Check every connection, including the ones opened after the initial Ping.
func TestSQLiteWorkerPool(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue #1")
	if err := os.Mkdir(root, 0700); err != nil {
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
	ctx := context.Background()
	var pool []*sql.Conn
	for range 8 {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		pool = append(pool, c)
		for pragma, want := range map[string]string{"busy_timeout": "15000", "journal_mode": "wal", "synchronous": "2"} {
			var got string
			if err = c.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil || got != want {
				t.Fatalf("%s: got %s, want %s (%v)", pragma, got, want, err)
			}
		}
	}
	if _, err = db.Exec("INSERT INTO config VALUES('test_counter','0')"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, len(pool))
	for _, conn := range pool {
		go func() {
			for range 10 {
				tx, err := conn.BeginTx(ctx, nil)
				if err != nil {
					done <- err
					return
				}
				var n int
				if err = tx.QueryRow("SELECT value FROM config WHERE key='test_counter'").Scan(&n); err == nil {
					_, err = tx.Exec("UPDATE config SET value=? WHERE key='test_counter'", n+1)
				}
				if err != nil {
					tx.Rollback()
					done <- err
					return
				}
				if err = tx.Commit(); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	for range pool {
		if err = <-done; err != nil {
			t.Error(err)
		}
	}
	ro, err := store.OpenReadOnly(filepath.Join(root, "engine.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var n, queryOnly, timeout int
	err = ro.QueryRow("SELECT value,query_only,timeout FROM config,pragma_query_only,pragma_busy_timeout WHERE key='test_counter'").Scan(&n, &queryOnly, &timeout)
	if err != nil || n != 80 || queryOnly != 1 || timeout != 3000 {
		t.Fatal(n, queryOnly, timeout, err)
	}
}

func TestEightWorkers(t *testing.T) {
	exerciseWorkers(t, t.TempDir(), 8, 2)
}

// Exercise real reservations, sessions, completion and delivery. Only
// the provider and Slack are simulated. Never run against a live profile.
func exerciseWorkers(t *testing.T, root string, limit, rounds int) {
	t.Helper()
	lanes := 2 * limit
	total := rounds * lanes
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(root, true)
	must(err)
	defer db.Close()
	must(initDB(db))
	var before int64
	must(db.QueryRow("SELECT coalesce(max(id),0) FROM jobs").Scan(&before))
	var active int
	must(db.QueryRow("SELECT count(*) FROM jobs WHERE status IN ('running','pending','retry_wait','ready','sending','error_ready')").Scan(&active))
	if active != 0 {
		t.Fatal("expected an idle fixture")
	}
	tx, err := db.Begin()
	must(err)
	defer tx.Rollback()
	_, err = tx.Exec("INSERT OR REPLACE INTO config VALUES('workers',?)", limit)
	must(err)
	for i := 0; i < total; i++ {
		e := Event{"channel": event.BotDM, "user": event.Owner, "kind": "request", "ts": fmt.Sprint(10000 + i), "thread_ts": fmt.Sprint(1000 + i%lanes), "text": "teste de fila"}
		_, err = tx.Exec("INSERT INTO jobs(event_key,event,conversation,created,updated,motor,kind,status) VALUES(?,?,?,?,?,'codex','request','pending')", event.Key(e), base.JSON(e), event.Conversation(e), 100+i*10, 100+i*10)
		must(err)
	}
	must(tx.Commit())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	gate := make(chan struct{})
	var mu sync.Mutex
	peak, started, working := 0, 0, 0
	busy := map[string]bool{}
	seen := map[int64]bool{}
	last := map[string]int64{}
	worker := func(ctx context.Context, j Job) (string, error) {
		mu.Lock()
		if seen[j.ID] || busy[j.Conversation] || j.ID <= last[j.Conversation] || len(j.Events) != 1 {
			t.Error("duplicate or out of order")
		}
		if last[j.Conversation] != 0 && j.Session != "session-"+j.Conversation {
			t.Error("session was not resumed")
		}
		last[j.Conversation] = j.ID
		busy[j.Conversation] = true
		seen[j.ID] = true
		started++
		working++
		peak = max(peak, working)
		if started == limit {
			close(gate)
		}
		mu.Unlock()
		defer func() { mu.Lock(); delete(busy, j.Conversation); mu.Unlock() }()
		rt := Runtime{Root: root, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil },
			Execute: func(ctx context.Context, _ engine.Request) (string, string, map[string]int, error) {
				// The next job may start as soon as this one is saved, so it stops
				// counting before that.
				defer func() { mu.Lock(); working--; mu.Unlock() }()
				select {
				case <-gate:
				case <-ctx.Done():
					return "", "", nil, ctx.Err()
				}
				time.Sleep(time.Duration(j.ID%4+1) * time.Millisecond)
				return "session-" + j.Conversation, "ok", nil, nil
			}}
		return rt.perform(ctx, j)
	}
	disp := Dispatcher{DB: db, Clock: time.Now, Foreground: worker}
	drain := make(chan struct{})
	stopped := make(chan error, 1)
	start := time.Now()
	go func() { stopped <- disp.Serve(ctx, drain) }()
	joined := false
	defer func() {
		if !joined {
			cancel()
			<-stopped
		}
	}()
	sent := map[int64]bool{}
	for len(sent) < total {
		select {
		case err := <-stopped:
			joined = true
			t.Fatal("dispatcher stopped", err)
		case <-ctx.Done():
			t.Fatal("timeout", len(sent))
		default:
		}
		ok, err := deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
			if p.Job <= before || sent[p.Job] || p.Text != "ok" {
				t.Fatal("unexpected delivery")
			}
			sent[p.Job] = true
			return slack.Receipt{OK: true, TS: fmt.Sprint(p.Job)}, nil
		}, time.Now)
		must(err)
		if !ok {
			time.Sleep(2 * time.Millisecond)
		}
	}
	close(drain)
	err = <-stopped
	joined = true
	must(err)
	elapsed := time.Since(start)
	if peak != limit || len(seen) != total || len(last) != lanes {
		t.Fatal("unexpected concurrency", peak, len(seen), len(last))
	}
	var done, runs, unique int
	must(db.QueryRow("SELECT count(*),count(DISTINCT job_id) FROM job_runs WHERE job_id>? AND finished IS NOT NULL", before).Scan(&runs, &unique))
	must(db.QueryRow("SELECT count(*) FROM jobs WHERE id>? AND status='done'", before).Scan(&done))
	if done != total || runs != total || unique != total {
		t.Fatal("mismatched counts", done, runs, unique)
	}
	must(db.Close())
	ro, err := store.OpenReadOnly(filepath.Join(root, "engine.sqlite3"))
	must(err)
	defer ro.Close()
	var intact string
	must(ro.QueryRow("PRAGMA integrity_check").Scan(&intact))
	if intact != "ok" {
		t.Fatal("integrity check failed")
	}
	t.Logf("peak=%d jobs=%d runs=%d delivered=%d elapsed=%v", peak, done, runs, len(sent), elapsed)
}

func TestRaisedWorkerLimit(t *testing.T) {
	exerciseWorkers(t, t.TempDir(), 16, 2)
	exerciseWorkers(t, t.TempDir(), 32, 2)
}

func TestWorkerSettings(t *testing.T) {
	db, _, event := panelFixture(t)
	check := func(want int) {
		t.Helper()
		panelDo(t, db, func(tx *sql.Tx) error {
			s, err := status(tx)
			if s.Workers != want {
				t.Errorf("workers=%d want %d", s.Workers, want)
			}
			return err
		})
	}
	check(8)
	set := func(text string) {
		event["text"] = text
		panelDo(t, db, func(tx *sql.Tx) error {
			msg, err := command(tx, 0, event)
			if msg == "" {
				t.Error("not handled locally")
			}
			return err
		})
	}
	set("paralelo 32")
	check(32)
	for _, invalid := range []string{"paralelo 0", "paralelo -1", "paralelo 999999999999999999999"} {
		set(invalid)
		check(32)
	}
	if err := initDB(db); err != nil {
		t.Fatal(err)
	}
	check(32)
	if _, err := panel.SetWorkers(db, Event{"expected_workers": 32, "workers": 3}); err != nil {
		t.Fatal(err)
	}
	if err := initDB(db); err != nil {
		t.Fatal(err)
	}
	check(3)
}

// Changing the target affects the next reservation, not jobs already owned.
func TestReduceLiveLimit(t *testing.T) {
	db := fixture(t)
	for i := 0; i < 10; i++ {
		e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": fmt.Sprint(100 + i), "text": "teste"}
		if _, err := db.Exec("INSERT INTO jobs(event_key,event,kind,conversation,motor,created,updated) VALUES(?,?,'request',?,'codex',1,1)", event.Key(e), base.JSON(e), event.Conversation(e)); err != nil {
			t.Fatal(err)
		}
	}
	d := Dispatcher{DB: db, Clock: time.Now}
	claimNext := func(want int64) {
		t.Helper()
		j, err := d.reserve()
		if err != nil || (j == nil) != (want == 0) || j != nil && j.ID != want {
			t.Fatalf("expected job %d, got %v (%v)", want, j, err)
		}
	}
	for id := int64(1); id <= 8; id++ {
		claimNext(id)
	}
	claimNext(0)
	if _, err := panel.SetWorkers(db, Event{"expected_workers": 8, "workers": 2}); err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 7; id++ {
		claimNext(0)
		result, err := db.Exec("UPDATE jobs SET status='done' WHERE id=? AND status='running'", id)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := result.RowsAffected(); n != 1 {
			t.Fatal("in-flight job interrupted")
		}
	}
	claimNext(9)
	claimNext(0)
	if _, err := panel.SetWorkers(db, Event{"expected_workers": 2, "workers": 16}); err != nil {
		t.Fatal(err)
	}
	claimNext(10)
}
