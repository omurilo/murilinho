package app

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"murilinho/internal/event"
	"murilinho/internal/slack"
)

func deliveryDB(t *testing.T, channel string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(`CREATE TABLE jobs(id INTEGER PRIMARY KEY,event_key TEXT,status TEXT,event TEXT,response TEXT,error TEXT,updated REAL);
 CREATE TABLE config(key TEXT PRIMARY KEY,value TEXT);
 CREATE TABLE thread_routes(conversation TEXT PRIMARY KEY,thread_ts TEXT NOT NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO jobs(id,event_key,status,event,response) VALUES (1,?,'ready',json_object('kind','request','channel',?,'ts','1'),'resultado')`, "request:"+channel+":1", channel)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSlackDelivery(t *testing.T) {
	db := deliveryDB(t, "Dpersonal")
	now := time.Unix(300, 0)
	clock := func() time.Time { return now }
	var posts []slack.Post
	send := func(ctx context.Context, p slack.Post) (slack.Receipt, error) {
		posts = append(posts, p)
		var state string
		if err := db.QueryRow("SELECT status FROM jobs WHERE id=1").Scan(&state); err != nil || state != "sending" {
			t.Fatal(state, err)
		}
		if p.Channel != event.BotDM || p.Thread != "" {
			t.Fatal("resposta destinada à DM errada")
		}
		if len(posts) == 1 {
			return slack.Receipt{RateLimited: true, RetryAfter: 5 * time.Second}, nil
		}
		return slack.Receipt{OK: true, TS: "900.1"}, nil
	}
	for _, want := range []bool{true, false, true, false} {
		sent, err := deliverOne(context.Background(), db, send, clock)
		if err != nil || sent != want {
			t.Fatal(sent, err)
		}
		now = now.Add(3 * time.Second)
	}
	if len(posts) != 2 || posts[0].ClientID != posts[1].ClientID {
		t.Fatal("reenvio inconsistente")
	}
	var route string
	if err := db.QueryRow("SELECT thread_ts FROM thread_routes WHERE conversation='Dpersonal:1'").Scan(&route); err != nil || route != "900.1" {
		t.Fatal(route, err)
	}
}
func TestLostSlackReceipt(t *testing.T) {
	db := deliveryDB(t, event.BotDM)
	calls := 0
	send := func(ctx context.Context, p slack.Post) (slack.Receipt, error) {
		calls++
		return slack.Receipt{}, errors.New("conexão encerrada após envio")
	}
	for i := 0; i < 2; i++ {
		if _, err := deliverOne(context.Background(), db, send, time.Now); err != nil {
			t.Fatal(err)
		}
	}
	var state string
	if err := db.QueryRow("SELECT status FROM jobs").Scan(&state); err != nil || state != "delivery_uncertain" || calls != 1 {
		t.Fatal(state, calls, err)
	}
}
