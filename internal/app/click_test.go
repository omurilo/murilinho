package app

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

// Another writer holds the database while the owner clicks.
func holdDB(t *testing.T, root string) func() {
	t.Helper()
	other, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	var tx *sql.Tx
	if tx, err = other.Begin(); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("INSERT OR REPLACE INTO config VALUES('held','1')"); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback() }
}

func TestClickOnBusyDatabase(t *testing.T) {
	prev := clickTimeout
	clickTimeout = 200 * time.Millisecond
	defer func() { clickTimeout = prev }()
	for _, recovers := range []bool{true, false} {
		c := renewFixture(t, true)
		type call struct {
			method string
			body   Event
		}
		calls := make(chan call, 4)
		w := &slackWatcher{db: c.db, api: func(_ context.Context, _, method string, p map[string]any) (Event, error) {
			calls <- call{method, Event(p)}
			return Event{"ok": true}, nil
		}}
		release := holdDB(t, c.r.Root)
		p := renewPayload(nil)
		if !decisionButton(p) {
			t.Fatal("not recognized")
		}
		// The socket loop must not wait, and closing it must not drop the click.
		ctx, stop := context.WithCancel(context.Background())
		start := time.Now()
		w.decide(ctx, p)
		stop()
		if time.Since(start) > 100*time.Millisecond {
			t.Fatal("blocked the connection")
		}
		if recovers {
			time.Sleep(300 * time.Millisecond)
			release()
		}
		w.clicks.Wait()
		got := <-calls
		status, _ := c.job(t)
		if recovers && (got.method != "chat.update" || !strings.Contains(got.body.Str("text"), "Pedido renovado") || status != "pending") {
			t.Fatal("click lost", got, status)
		}
		if !recovers {
			release()
			if got.method != "chat.postMessage" || got.body.Str("thread_ts") != renewTS || !strings.Contains(got.body.Str("text"), "aprovação #1") || status != "needs_review" {
				t.Fatal("no warning", got, status)
			}
		}
		if len(calls) != 0 {
			t.Fatal("extra message")
		}
	}
}

func TestInvalidClickIsSilent(t *testing.T) {
	c := renewFixture(t, true)
	w := &slackWatcher{db: c.db, api: func(context.Context, string, string, map[string]any) (Event, error) {
		t.Error("answered an invalid click")
		return nil, nil
	}}
	p := renewPayload(nil)
	base.Map(p["user"])["id"] = "UOUTRO"
	w.decide(context.Background(), p)
	w.clicks.Wait()
	if status, _ := c.job(t); status != "needs_review" {
		t.Fatal(status)
	}
}
