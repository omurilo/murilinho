package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/slack"
)

const workTest = "C0TRABALHO1"

func useWork(t *testing.T, id string) {
	t.Helper()
	old := workChannel()
	workActive.Store(id)
	t.Cleanup(func() { workActive.Store(old) })
}

func TestWorkChannelDecisions(t *testing.T) {
	event := func(ch, user, text string) Event {
		return Event{"kind": "request", "user": user, "channel": ch, "ts": "2", "text": text}
	}
	useWork(t, "")
	if a, _ := eventDecision(event(workTest, owner, "tá vivo?")); a != "ignore" {
		t.Fatal("listening before the owner's choice")
	}
	useWork(t, workTest)
	if a, _ := eventDecision(event(workTest, owner, "tá vivo?")); a != "ai" {
		t.Fatal("ignored owner in the work channel")
	}
	for _, e := range []Event{event(workTest, "UOUTRO", "permissão admin"), event("C0OUTRO0001", owner, "tá vivo?"), event("", owner, "x")} {
		if a, _ := eventDecision(e); a != "ignore" {
			t.Fatal("accepted", e)
		}
	}
	m := Event{"type": "message", "channel_type": "group", "channel": workTest, "user": owner, "ts": "3.1", "text": "oi"}
	oldTeam, oldApp := slackTeam, botAppID
	defer func() { slackTeam, botAppID = oldTeam, oldApp }()
	slackTeam, botAppID = "T1", "A1"
	payload := Event{"team_id": "T1", "api_app_id": "A1", "event": m}
	if e := watchSocketEvent(payload); e.Str("kind") != "request" {
		t.Fatal(e)
	}
	m["user"] = "UOUTRO"
	if watchSocketEvent(payload) != nil {
		t.Fatal("another member became the owner")
	}
	m["user"], m["channel"] = owner, "C0OUTRO0001"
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
		if err != nil || tx.Commit() != nil || refreshWork(db) != nil {
			t.Fatal(err)
		}
		return out
	}
	event := func(ch, text string) Event {
		return Event{"kind": "request", "user": owner, "channel": ch, "ts": "2", "text": text}
	}
	if send(event(botDM, "canal aqui")); workChannel() != "" {
		t.Fatal("DM accepted as channel")
	}
	other := event(workTest, "<@"+botUser+"> canal aqui")
	other["user"], other["kind"] = "UOUTRO", "bot_mention"
	if send(other); workChannel() != "" {
		t.Fatal("changed by another user")
	}
	if out := send(event(workTest, "<@"+botUser+"> canal aqui")); workChannel() != workTest || !strings.Contains(out, "quem estiver no canal") {
		t.Fatal(out)
	}
	if out := send(event(workTest, "permissão perguntar")); permissionMode(db) != modeAsk {
		t.Fatal(out)
	}
	if out := send(event(workTest, "canal desligar")); workChannel() != "" {
		t.Fatal(out)
	}
	if send(event(workTest, "permissão admin")); permissionMode(db) != modeAsk {
		t.Fatal("privileged command after leaving")
	}
	if send(event(botDM, "canal <#C0TRABALHO1|trabalho>")); workChannel() != workTest {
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
			return Event{"messages": []Event{{"ts": reply, "thread_ts": old, "user": owner, "text": "na thread"}, {"ts": reply + "1", "user": "UOUTRO", "text": "intruso"}}}, nil
		}
		return Event{"messages": []Event{{"ts": old, "user": owner, "text": "antes da escolha", "latest_reply": reply}, {"ts": msg, "user": owner, "text": "agora"}, {"ts": msg + "1", "user": "UOUTRO", "text": "intruso"}}}, nil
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
		{workTest, "9.1", workTest, "9.1"}, {"C0OUTRO0001", "9.1", workTest, ""}, {botDM, "9.1", botDM, "9.1"},
	} {
		if ch, th := approvalPlace(Event{"channel": c.from, "thread_ts": c.thread, "ts": "9.2"}); ch != c.ch || th != c.want {
			t.Error(c, ch, th)
		}
	}
	notice := Event{"kind": "system_notice", "channel": workTest, "thread_ts": "9.1"}
	if ch, th := eventDestination(notice); ch != workTest || th != "9.1" {
		t.Fatal(ch, th)
	}
	if ch, th := eventDestination((Event{"kind": "system_notice", "channel": botDM, "thread_ts": "9.1"})); ch != botDM || th != "9.1" {
		t.Fatal("an approval in the DM stays in its thread", ch, th)
	}
	useWork(t, "")
	if ch, th := eventDestination(notice); ch != botDM || th != "" {
		t.Fatal("notice reached a channel no longer chosen")
	}
	if ch, _ := approvalPlace(Event{"channel": workTest, "ts": "1"}); ch != botDM {
		t.Fatal(ch)
	}
}
