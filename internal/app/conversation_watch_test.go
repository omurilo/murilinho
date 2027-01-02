package app

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/event"
)

func TestWatchTarget(t *testing.T) {
	e := Event{"_screen": Event{"channel": "D123", "thread_ts": "1700000000.000001"}}
	for _, c := range [][4]string{
		{"thread", "<https://sample.slack.com/archives/C123/p1700000000000002?thread_ts=1700000000.000001&amp;cid=C123|link>", "C123", "1700000000.000001"},
		{"thread", "https://slack.com/archives/G123/p1700000000000002", "G123", "1700000000.000002"},
		{"dm", "https://sample.slack.com/archives/D123/p1700000000000002", "D123", ""},
		{"dm", "aqui", "D123", ""},
		{"thread", "", "D123", "1700000000.000001"},
		{"thread", "https://example.org/archives/C123/p1700000000000002", "", ""},
		{"thread", "https://slack.com/archives/C123", "", ""},
		{"dm", "https://slack.com/archives/" + event.BotDM, "", ""},
		{"dm", "https://slack.com.invalid/archives/D123", "", ""},
	} {
		ch, root := watchTarget(e, c[0], c[1])
		if ch != c[2] || root != c[3] {
			t.Fatal(c, ch, root)
		}
	}
}

func TestWatchDMPrivateBatch(t *testing.T) {
	db, _, e := panelFixture(t)
	e["ts"] = "1700000000.000001"
	e["text"] = "acompanhar dm <https://sample.slack.com/archives/D123/p1699999999000001>"
	e["attachments"] = []any{Event{"text": "unfurl"}}
	run := func(id int64, want string) {
		t.Helper()
		panelDo(t, db, func(tx *sql.Tx) error {
			reply, err := command(tx, id, e)
			if !strings.Contains(reply, want) {
				t.Fatalf("want %q got %q", want, reply)
			}
			return err
		})
	}
	run(1, "#1")
	run(2, "Já existe")
	e["text"] = "acompanhamentos"
	run(3, "#1 · DM")
	ctx := context.Background()
	r := Runtime{DB: db}
	count := 0
	api := func(_ context.Context, identity, method string, p map[string]any) (Event, error) {
		if identity != "token" || p["channel"] != "D123" {
			t.Fatal(identity, method)
		}
		switch method {
		case "conversations.info":
			return Event{"channel": Event{"id": "D123", "is_im": true}}, nil
		case "conversations.members":
			return Event{"members": []any{event.Owner}}, nil
		case "conversations.history":
			count++
			if p["cursor"] == "next" {
				return Event{"messages": []Event{{"ts": "1700000001.000001", "user": "UOTHER", "text": "secret detail"}, {"ts": "1700000002.000001", "user": event.Owner}}}, nil
			}
			return Event{"messages": []Event{{"ts": "1700000003.000001", "user": "UOTHER"}, {"ts": "1700000004.000001", "user": event.BotUser}}, "response_metadata": Event{"next_cursor": "next"}}, nil
		}
		t.Fatal(method)
		return nil, nil
	}
	for range 2 {
		if _, err := db.Exec("UPDATE agent_thread_watch SET due=1"); err != nil {
			t.Fatal(err)
		}
		if err := r.checkConversation(ctx, api); err != nil {
			t.Fatal(err)
		}
	}
	var body, raw string
	var n int
	if err := db.QueryRow("SELECT count(*),response,event FROM jobs WHERE kind='system_notice'").Scan(&n, &body, &raw); err != nil || n != 1 || count != 4 || !strings.Contains(body, "2 novas mensagens") || !strings.Contains(body, "D123/p1700000001000001") || strings.Contains(body+raw, "secret detail") || base.Parse(raw).Str("channel") != event.BotDM || event.Thread(base.Parse(raw)) != event.Thread(e) {
		t.Fatal(err, count, n, body)
	}
	delete(e, "attachments")
	e["text"] = "parar acompanhamento #1"
	run(4, "encerrado")
	e["text"] = "acompanhamentos"
	run(5, "Nenhum")
}
func TestWatchDMRequiresMembership(t *testing.T) {
	api := func(_ context.Context, identity, method string, p map[string]any) (Event, error) {
		switch method {
		case "conversations.info":
			return Event{"channel": Event{"id": "G123", "is_mpim": true}}, nil
		case "conversations.members":
			return Event{"members": []any{"UOTHER"}}, nil
		}
		t.Fatal("read without membership")
		return nil, nil
	}
	_, _, _, code := conversationBatch(context.Background(), api, "G123", "", "1700000000.000001")
	if code != "unverified_dm" {
		t.Fatal(code)
	}
}
