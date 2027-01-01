package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// A reply sent to an old thread while the bot was down must reach the queue once.
func TestMissedReplyInOldThread(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = initDB(db); err != nil {
		t.Fatal(err)
	}
	useWork(t, "")
	old := "1000.000000"
	reply := func(ts, user, text string) Event {
		return Event{"user": user, "ts": ts, "thread_ts": old, "text": text}
	}
	match := func(ch, ts, thread, user string) Event {
		link := "https://x.slack.com/archives/" + ch + "/p1"
		if thread != "" {
			link += "?thread_ts=" + thread
		}
		return Event{"channel": Event{"id": ch}, "ts": ts, "user": user, "permalink": link}
	}
	reads := 0
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		switch method {
		case "search.messages":
			if who != "token" || p["query"] != "from:<@"+owner+">" {
				t.Fatal(who, p)
			}
			return Event{"messages": Event{"matches": []Event{
				match("COTHER", "500140.000000", old, owner), // not a place for orders
				match(botDM, "500130.000000", "", owner),     // main box, has its own cursor
				match(botDM, "500120.000000", old, owner),
				match(botDM, "500110.000000", old, owner), // already queued
				match(botDM, "400000.000000", "900.000000", owner),
			}}}, nil
		case "conversations.replies":
			reads++
			if who != "bot_token" || p["channel"] != botDM || p["ts"] != old {
				t.Fatal(who, p)
			}
			return Event{"messages": []Event{{"ts": old, "user": botUser}, reply("500110.000000", owner, "conhecida"), reply("500120.000000", owner, "pode remover"), reply("500121.000000", "UOTHER", "não vale")}}, nil
		}
		t.Fatal(method)
		return nil, nil
	}
	w, err := newSlackWatcher(root, api, time.Unix(500100, 0))
	if err != nil {
		t.Fatal(err)
	}
	w.db = db
	if _, err = db.Exec("INSERT INTO jobs(event_key,event,created,updated) VALUES(?,'{}',1,1)", "request:"+botDM+":500110.000000"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = w.missed(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "events.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	e, ok := parseEvent([]byte(lines[0]))
	if len(lines) != 1 || !ok || e.Str("text") != "pode remover" || eventThread(e) != old || e.Str("kind") != "request" {
		t.Fatal(lines)
	}
	if reads == 0 || w.state.Str("own") != "500140.000000" {
		t.Fatal(reads, w.state["own"])
	}
}

func TestMissedKeepsCursorOnFailure(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = initDB(db); err != nil {
		t.Fatal(err)
	}
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		if method == "search.messages" {
			return Event{"messages": Event{"matches": []Event{{"channel": Event{"id": botDM}, "ts": "500120.000000", "user": owner, "permalink": "https://x.slack.com/p1?thread_ts=1000.000000"}}}}, nil
		}
		return nil, &slack.Problem{Code: "internal_error"}
	}
	w, err := newSlackWatcher(root, api, time.Unix(500100, 0))
	if err != nil {
		t.Fatal(err)
	}
	w.db = db
	before := w.state.Str("own")
	if err = w.missed(context.Background()); err == nil || w.state.Str("own") != before {
		t.Fatal(err, w.state["own"])
	}
}
