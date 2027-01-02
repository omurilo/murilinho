package listen

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

const workTest = "C0TRABALHO1"

func useWork(t *testing.T, id string) {
	t.Helper()
	old := event.WorkChannel()
	event.SetWorkChannel(id)
	t.Cleanup(func() { event.SetWorkChannel(old) })
}

func TestWorkPolling(t *testing.T) {
	useWork(t, "")
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	reply := slack.Stamp(time.Now().Add(3 * time.Second))
	msg := slack.Stamp(time.Now().Add(2 * time.Second))
	old := slack.Stamp(time.Now().Add(-time.Hour))
	api := func(_ context.Context, who, method string, p map[string]any) (Event, error) {
		if p["channel"] != workTest || who != "bot_token" {
			t.Fatal(who, p)
		}
		if method == "conversations.replies" {
			return Event{"messages": []Event{{"ts": reply, "thread_ts": old, "user": event.Owner, "text": "na thread"}, {"ts": reply + "1", "user": "UOUTRO", "text": "intruso"}}}, nil
		}
		return Event{"messages": []Event{{"ts": old, "user": event.Owner, "text": "antes da escolha", "latest_reply": reply}, {"ts": msg, "user": event.Owner, "text": "agora"}, {"ts": msg + "1", "user": "UOUTRO", "text": "intruso"}}}, nil
	}
	w, err := New(root, api, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w.DB = db
	if err = w.work(context.Background(), false); err != nil || len(w.recent) != 0 {
		t.Fatal("read without a channel", err)
	}
	if _, err = db.Exec("INSERT INTO config VALUES('work_channel',?)", workTest); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = w.work(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(w.recent, " "); len(w.recent) != 2 || !strings.Contains(got, msg) || !strings.Contains(got, reply) {
		t.Fatal(got)
	}
	var state string
	if db.QueryRow("SELECT value FROM config WHERE key='work_channel_state'").Scan(&state) != nil || state != "ok" {
		t.Fatal(state)
	}
}
