package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/slack"
)

const workTest = "C0TRABALHO1"

func useWork(t *testing.T, id string) {
	t.Helper()
	old := event.WorkChannel()
	event.SetWorkChannel(id)
	t.Cleanup(func() { event.SetWorkChannel(old) })
}

func TestWorkChannelDecisions(t *testing.T) {
	said := func(ch, user, text string) Event {
		return Event{"kind": "request", "user": user, "channel": ch, "ts": "2", "text": text}
	}
	useWork(t, "")
	if a, _ := eventDecision(said(workTest, event.Owner, "tá vivo?")); a != "ignore" {
		t.Fatal("listening before the owner's choice")
	}
	useWork(t, workTest)
	if a, _ := eventDecision(said(workTest, event.Owner, "tá vivo?")); a != "ai" {
		t.Fatal("ignored owner in the work channel")
	}
	for _, e := range []Event{said(workTest, "UOUTRO", "permissão admin"), said("C0OUTRO0001", event.Owner, "tá vivo?"), said("", event.Owner, "x")} {
		if a, _ := eventDecision(e); a != "ignore" {
			t.Fatal("accepted", e)
		}
	}
	m := Event{"type": "message", "channel_type": "group", "channel": workTest, "user": event.Owner, "ts": "3.1", "text": "oi"}
	oldTeam, oldApp := event.Team, event.AppID
	defer func() { event.Team, event.AppID = oldTeam, oldApp }()
	event.Team, event.AppID = "T1", "A1"
	payload := Event{"team_id": "T1", "api_app_id": "A1", "event": m}
	if e := watchSocketEvent(payload); e.Str("kind") != "request" {
		t.Fatal(e)
	}
	m["user"] = "UOUTRO"
	if watchSocketEvent(payload) != nil {
		t.Fatal("another member became the owner")
	}
	m["user"], m["channel"] = event.Owner, "C0OUTRO0001"
	if watchSocketEvent(payload) != nil {
		t.Fatal("wrong channel")
	}
}

func TestWorkCommand(t *testing.T) {
	useWork(t, "")
	db, _, _ := panelFixture(t)
	send := func(e Event) string {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		out, err := command(tx, 1, e)
		if err != nil || tx.Commit() != nil || event.RefreshWork(db) != nil {
			t.Fatal(err)
		}
		return out
	}
	said := func(ch, text string) Event {
		return Event{"kind": "request", "user": event.Owner, "channel": ch, "ts": "2", "text": text}
	}
	if send(said(event.BotDM, "canal aqui")); event.WorkChannel() != "" {
		t.Fatal("DM accepted as channel")
	}
	other := said(workTest, "<@"+event.BotUser+"> canal aqui")
	other["user"], other["kind"] = "UOUTRO", "bot_mention"
	if send(other); event.WorkChannel() != "" {
		t.Fatal("changed by another user")
	}
	if out := send(said(workTest, "<@"+event.BotUser+"> canal aqui")); event.WorkChannel() != workTest || !strings.Contains(out, "quem estiver no canal") {
		t.Fatal(out)
	}
	if out := send(said(workTest, "permissão perguntar")); gate.Mode(db) != engine.ModeAsk {
		t.Fatal(out)
	}
	if out := send(said(workTest, "canal desligar")); event.WorkChannel() != "" {
		t.Fatal(out)
	}
	if send(said(workTest, "permissão admin")); gate.Mode(db) != engine.ModeAsk {
		t.Fatal("privileged command after leaving")
	}
	if send(said(event.BotDM, "canal <#C0TRABALHO1|trabalho>")); event.WorkChannel() != workTest {
		t.Fatal("channel reference")
	}
}

func TestWorkPolling(t *testing.T) {
	useWork(t, "")
	db, root, _ := panelFixture(t)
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
	w, err := newSlackWatcher(root, api, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w.db = db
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

func TestWorkApprovalPlace(t *testing.T) {
	useWork(t, workTest)
	for _, c := range []struct{ from, thread, ch, want string }{
		{workTest, "9.1", workTest, "9.1"}, {"C0OUTRO0001", "9.1", workTest, ""}, {event.BotDM, "9.1", event.BotDM, "9.1"},
	} {
		if ch, th := event.ApprovalPlace(Event{"channel": c.from, "thread_ts": c.thread, "ts": "9.2"}); ch != c.ch || th != c.want {
			t.Error(c, ch, th)
		}
	}
	notice := Event{"kind": "system_notice", "channel": workTest, "thread_ts": "9.1"}
	if ch, th := event.Destination(notice); ch != workTest || th != "9.1" {
		t.Fatal(ch, th)
	}
	if ch, th := event.Destination((Event{"kind": "system_notice", "channel": event.BotDM, "thread_ts": "9.1"})); ch != event.BotDM || th != "9.1" {
		t.Fatal("an approval in the DM stays in its thread", ch, th)
	}
	useWork(t, "")
	if ch, th := event.Destination(notice); ch != event.BotDM || th != "" {
		t.Fatal("notice reached a channel no longer chosen")
	}
	if ch, _ := event.ApprovalPlace(Event{"channel": workTest, "ts": "1"}); ch != event.BotDM {
		t.Fatal(ch)
	}
}
