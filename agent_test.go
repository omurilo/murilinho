package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAgentQuota(t *testing.T) {
	db, root, _ := panelFixture(t)
	now := time.Now()
	input := fmt.Sprintf(`{"unrelated":"discard","rate_limits":{"five_hour":{"used_percentage":12.5,"resets_at":%d},"seven_day":{"used_percentage":101,"resets_at":%d}}}`, now.Unix()+900, now.Unix()+900)
	if err := importStatusLine(db, strings.NewReader(input)); err != nil {
		t.Fatal(err)
	}
	r := Runtime{DB: db}
	if err := r.observe(0, 0, Event{"type": "rate_limit_event", "rate_limit_info": Event{"rateLimitType": "seven_day", "utilization": 0.8, "resetsAt": int(now.Unix() + 300)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE jobs SET motor='claude' WHERE id=1;
 INSERT INTO job_runs(job_id,worker,started,heartbeat,finished,stage,usage_json) VALUES(1,1,1,1,unixepoch(),'ok','{"cost_micro_usd":125000,"input_tokens":31,"output_tokens":4}')`); err != nil {
		t.Fatal(err)
	}
	reads := 0
	read := func(context.Context, string, []string) Event { reads++; return nil }
	s, err := quotaStatus(context.Background(), db, root, "claude", read)
	if err != nil || reads != 0 || !strings.Contains(s, "87.5% restantes") || !strings.Contains(s, "20.0% restantes") || !strings.Contains(s, "0.1250") || !strings.Contains(s, "entrada 31") {
		t.Fatal(s, err)
	}
	v, err := homeView(context.Background(), db, root, read)
	if err != nil || reads != 1 || !strings.Contains(jsonText(v), "87.5%") || !strings.Contains(jsonText(v), "Cota do codex") || strings.Contains(jsonText(v), "discard") {
		t.Fatal(err, v)
	}
	if len(claudeWindows(db, now.Add(time.Hour))) != 0 {
		t.Fatal("stale window")
	}
}
func TestAgentPersonalNotes(t *testing.T) {
	db, _, e := panelFixture(t)
	panelDo(t, db, func(tx *sql.Tx) error {
		for _, text := range []string{"memória cliente = acesso somente por SSO", "rotina resumo = resuma os dados"} {
			e["text"] = text
			if reply, err := agentCommand(tx, 1, e); err != nil || !strings.Contains(reply, "Salvei") {
				t.Fatal(reply, err)
			}
		}
		e["text"] = "projeto cliente confira"
		if reply, err := agentCommand(tx, 1, e); reply != "" || err != nil || obj(e["_reference"]).str("body") != "acesso somente por SSO" {
			t.Fatal(reply, err, e)
		}
		e["text"] = "ver rotina resumo"
		e["channel"] = "COTHER"
		if reply, err := agentCommand(tx, 1, e); reply != "" || err != nil {
			t.Fatal(reply, err)
		}
		return nil
	})
}
func TestAgentStopScope(t *testing.T) {
	db, _, e := panelFixture(t)
	now := time.Now()
	ts := slackStamp(now.Add(-10 * time.Second))
	e["ts"] = ts
	if _, err := db.Exec("UPDATE jobs SET status='running',conversation=?,event=? WHERE id=1", e.conversation(), jsonText(e)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO job_runs(job_id,worker,started,heartbeat,stage) VALUES(1,1,?,?, 'work')", now.Unix()-3, now.Unix()); err != nil {
		t.Fatal(err)
	}
	w := slackWatcher{db: db}
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	defer func() { slackTeam, botAppID = prevTeam, prevApp }()
	m := Event{"type": "agent_session_stopped", "channel": botDM, "thread_ts": ts, "event_ts": slackStamp(now), "user": "UOTHER"}
	p := Event{"event": m, "team_id": slackTeam, "api_app_id": botAppID}
	check := func(want int) {
		t.Helper()
		w.agentEvent(context.Background(), p)
		var n int
		if err := db.QueryRow("SELECT count(*) FROM agent_stops").Scan(&n); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	check(0)
	m["user"] = owner
	m["event_ts"] = ts
	check(0)
	m["event_ts"] = slackStamp(now)
	check(1)
	check(1)
}
func TestAgentSource(t *testing.T) {
	e := Event{"channel": botDM, "user": owner, "kind": "request", "ts": "1700000001.000000", "text": "olha isso aqui"}
	e["_screen"] = screenContext(Event{"entities": []Event{{"type": "slack#/types/channel_id", "value": "C123"}, {"type": "slack#/types/thread_ts", "value": "1700000000.000000"}}})
	calls := 0
	api := func(ctx context.Context, identity, method string, params map[string]any) (Event, error) {
		calls++
		if identity != "bot_token" || method != "conversations.replies" || params["channel"] != "C123" {
			t.Fatal(identity, method, params)
		}
		return Event{"messages": []Event{{"text": "externo", "ts": "1700000000.000000"}}}, nil
	}
	if rows, err := selectedHistory(context.Background(), api, e); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	e["text"] = "oi"
	_, _ = selectedHistory(context.Background(), api, e)
	e["user"] = "UOTHER"
	e["text"] = "olha isso aqui"
	_, _ = selectedHistory(context.Background(), api, e)
	if calls != 1 {
		t.Fatal(calls)
	}
}
func TestAgentWatch(t *testing.T) {
	db, _, e := panelFixture(t)
	e["text"] = "acompanhar pr <https://github.com/example/project/pull/42>"
	panelDo(t, db, func(tx *sql.Tx) error { _, err := agentCommand(tx, 1, e); return err })
	r := Runtime{DB: db}
	for i, state := range []string{"PENDING", "PENDING", "SUCCESS"} {
		if _, err := db.Exec("UPDATE agent_watches SET next=1 WHERE next>0"); err != nil {
			t.Fatal(err)
		}
		if err := r.checkPR(context.Background(), func(context.Context, string) Event {
			return Event{"state": "OPEN", "statusCheckRollup": []Event{{"state": state}}}
		}); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow("SELECT count(*) FROM jobs WHERE kind='system_notice'").Scan(&n); err != nil || n != []int{1, 1, 2}[i] {
			t.Fatal(n, err)
		}
	}
	if err := r.checkPR(context.Background(), func(context.Context, string) Event { t.Fatal("still polling"); return nil }); err != nil {
		t.Fatal(err)
	}
}
func TestAgentPeerIsolation(t *testing.T) {
	db, root, e := panelFixture(t)
	if _, err := db.Exec("UPDATE jobs SET status='done',response='primeira resposta' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	e["text"] = "revisar"
	e["_peer"] = "1"
	e["thread_ts"] = "1"
	e["ts"] = "2"
	if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(2,?,?,'request',?,'pending','codex',1,1)", e.key(), jsonText(e), e.conversation()); err != nil {
		t.Fatal(err)
	}
	var j *Job
	panelDo(t, db, func(tx *sql.Tx) error {
		if err := classify(tx, 2, e, 1); err != nil {
			return err
		}
		var err error
		j, err = claim(tx, unixNow())
		return err
	})
	if j == nil || j.Motor != "claude" {
		t.Fatal(j)
	}
	ran := false
	r := Runtime{DB: db, Root: root, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }, Execute: func(ctx context.Context, req ProviderRequest) (string, string, map[string]int, error) {
		ran = true
		if !req.Investigation || !req.ReadOnly || req.Session != "" || req.Auto != nil || req.Approve != nil || !strings.Contains(req.Prompt, "primeira resposta") {
			t.Fatal("review did not run in isolation")
		}
		return "peer", "revisão", nil, nil
	}}
	if _, err := r.perform(context.Background(), *j); err != nil || !ran {
		t.Fatal(err, ran)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM sessions").Scan(&count); err != nil || count != 0 {
		t.Fatal(err, count)
	}
}

func TestAgentDuoConfirmedOnly(t *testing.T) {
	db, _, e := panelFixture(t)
	e["text"] = "dupla claude analise o caso"
	panelDo(t, db, func(tx *sql.Tx) error {
		if _, err := agentCommand(tx, 1, e); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE jobs SET status='done' WHERE id=1"); err != nil {
			return err
		}
		for i, outcome := range []string{"blocked", "needs_review", "completed", "completed"} {
			if _, err := tx.Exec("INSERT OR REPLACE INTO review_outcomes VALUES(1,?)", outcome); err != nil {
				return err
			}
			if err := queueCritique(tx, 1, e, "1700000002.000000", 10); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRow("SELECT count(*) FROM jobs WHERE motor='codex' AND status='pending' AND json_extract(event,'$._peer')='1'").Scan(&n); err != nil || n != []int{0, 0, 1, 1}[i] {
				t.Fatal(err, n)
			}
		}
		return nil
	})
}

func TestAgentActionScope(t *testing.T) {
	db, _, e := panelFixture(t)
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	defer func() { slackTeam, botAppID = prevTeam, prevApp }()
	ts := slackStamp(time.Now())
	e["delivery_ts"] = ts
	if _, err := db.Exec("UPDATE jobs SET event=?,status='done' WHERE id=1", jsonText(e)); err != nil {
		t.Fatal(err)
	}
	clicked := make(chan struct{}, 2)
	w := slackWatcher{db: db, api: func(ctx context.Context, identity, method string, params map[string]any) (Event, error) {
		clicked <- struct{}{}
		return nil, nil
	}}
	a := agentButton("up", "Sim", "1")
	a["block_id"] = "agent:1"
	a["action_ts"] = ts
	p := Event{"type": "block_actions", "api_app_id": botAppID, "team": Event{"id": slackTeam}, "channel": Event{"id": botDM}, "user": Event{"id": "UOTHER"}, "container": Event{"type": "message", "message_ts": ts, "channel_id": botDM}, "message": Event{"user": botUser, "ts": ts}, "actions": []Event{a}}
	if w.agentAction(context.Background(), p) {
		t.Fatal("guest click")
	}
	p["user"] = Event{"id": owner}
	if !w.agentAction(context.Background(), p) || !w.agentAction(context.Background(), p) {
		t.Fatal("owner click")
	}
	select {
	case <-clicked:
	case <-time.After(time.Second):
		t.Fatal("no receipt")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM agent_feedback").Scan(&count); err != nil || count != 1 {
		t.Fatal(err, count)
	}
}
