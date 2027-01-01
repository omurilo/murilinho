package app

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/slack"
	"murilinho/internal/store"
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
	if err != nil || reads != 1 || !strings.Contains(s, "87.5% restantes") || !strings.Contains(s, "20.0% restantes") || !strings.Contains(s, "0.1250") || !strings.Contains(s, "entrada 31") {
		t.Fatal(s, err)
	}
	v, err := homeView(context.Background(), db, root, read)
	if err != nil || reads != 2 || !strings.Contains(base.JSON(v), "87.5%") || !strings.Contains(base.JSON(v), "Cota do codex") || strings.Contains(base.JSON(v), "discard") {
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
		if reply, err := agentCommand(tx, 1, e); reply != "" || err != nil || obj(e["_reference"]).Str("body") != "acesso somente por SSO" {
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
	ts := slack.Stamp(now.Add(-10 * time.Second))
	e["ts"] = ts
	if _, err := db.Exec("UPDATE jobs SET status='running',conversation=?,event=? WHERE id=1", eventConversation(e), base.JSON(e)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO job_runs(job_id,worker,started,heartbeat,stage) VALUES(1,1,?,?, 'work')", now.Unix()-3, now.Unix()); err != nil {
		t.Fatal(err)
	}
	w := slackWatcher{db: db}
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	defer func() { slackTeam, botAppID = prevTeam, prevApp }()
	m := Event{"type": "agent_session_stopped", "channel": botDM, "thread_ts": ts, "event_ts": slack.Stamp(now), "user": "UOTHER"}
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
	m["event_ts"] = slack.Stamp(now)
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
	if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(2,?,?,'request',?,'pending','codex',1,1)", eventKey(e), base.JSON(e), eventConversation(e)); err != nil {
		t.Fatal(err)
	}
	var j *Job
	panelDo(t, db, func(tx *sql.Tx) error {
		if err := classify(tx, 2, e, 1); err != nil {
			return err
		}
		var err error
		j, err = claim(tx, store.Now())
		return err
	})
	if j == nil || j.Motor != "claude" {
		t.Fatal(j)
	}
	ran := false
	r := Runtime{DB: db, Root: root, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }, Execute: func(ctx context.Context, req engine.Request) (string, string, map[string]int, error) {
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
	ts := slack.Stamp(time.Now())
	e["delivery_ts"] = ts
	if _, err := db.Exec("UPDATE jobs SET event=?,status='done' WHERE id=1", base.JSON(e)); err != nil {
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

func TestAgentQuietGrant(t *testing.T) {
	for _, state := range []string{"consumed", "granted"} {
		method, p := settled(botDM, "123", state, runSource, 1, 2)
		if method != "chat.delete" || p.Has("text") || p.Str("ts") != "123" || p.Str("channel") != botDM {
			t.Fatal(method, p)
		}
	}
	for _, state := range []string{"denied", "granted"} {
		if method, p := settled(botDM, "123", state, talkSource, 1, 2); method != "chat.update" || !p.Has("text") {
			t.Fatal("missing security notice")
		}
	}
}
func TestAgentProjectHistoryIsolation(t *testing.T) {
	db, _, e := panelFixture(t)
	panelDo(t, db, func(tx *sql.Tx) error {
		e["text"] = "memória web = serviço de exemplo"
		if _, err := agentCommand(tx, 1, e); err != nil {
			return err
		}
		e["text"] = "projeto web veja os testes"
		if _, err := agentCommand(tx, 1, e); err != nil {
			return err
		}
		for i, outcome := range []string{"completed", "blocked", "needs_review"} {
			if err := recordProject(tx, e, int64(i+1), Event{"outcome": outcome, "summary": "resultado", "decisions": []string{"decisão"}}); err != nil {
				return err
			}
		}
		items, err := projectFacts(tx, "web", 1)
		if err != nil || len(items) != 1 {
			t.Fatal(err, items)
		}
		e["text"] = "esquecer memória web"
		if _, err := agentCommand(tx, 2, e); err != nil {
			return err
		}
		e["text"] = "memória web = nova referência"
		if _, err := agentCommand(tx, 3, e); err != nil {
			return err
		}
		items, err = projectFacts(tx, "web", 3)
		if err != nil || len(items) > 0 {
			t.Fatal("stale facts")
		}
		return nil
	})
}
func TestAgentThreadSubscription(t *testing.T) {
	db, _, e := panelFixture(t)
	e["ts"] = "1700000002.000001"
	e["thread_ts"] = "1700000003.000001"
	e["_selected"] = Event{"channel": "C123", "thread_ts": "1700000000.000001"}
	panelDo(t, db, func(tx *sql.Tx) error { _, err := watchSelected(tx, 1, e); return err })
	r := Runtime{DB: db}
	api := func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
		if method != "conversations.replies" || p["ts"] != "1700000000.000001" || p["channel"] != "C123" {
			t.Fatal(method, p)
		}
		return Event{"messages": []Event{{"ts": "1700000005.000001", "text": "external content", "user": "UOTHER"}}}, nil
	}
	for range 2 {
		if _, err := db.Exec("UPDATE agent_thread_watch SET due=1"); err != nil {
			t.Fatal(err)
		}
		if err := r.checkConversation(context.Background(), api); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var body, raw string
	if err := db.QueryRow("SELECT count(*),response,event FROM jobs WHERE kind='system_notice'").Scan(&n, &body, &raw); err != nil || n != 1 || strings.Contains(body, "external content") || base.Parse(raw).Str("channel") != botDM {
		t.Fatal(err, n, body, raw)
	}
	panelDo(t, db, func(tx *sql.Tx) error { _, err := watchCommand(tx, 2, e, "parar acompanhamento #1"); return err })
	if err := r.checkConversation(context.Background(), func(context.Context, string, string, map[string]any) (Event, error) {
		t.Fatal("subscription active")
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
}
func TestAgentLivePlan(t *testing.T) {
	db, _, _ := panelFixture(t)
	if _, err := db.Exec("INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,first_seen,updated) VALUES(1,2,'one','web_search','private sample','completed',1,1)"); err != nil {
		t.Fatal(err)
	}
	plan := (Runtime{DB: db}).livePlan(1, 2, "Executando IA")
	if !strings.Contains(base.JSON(plan), "Pesquisar na web") || strings.Contains(base.JSON(plan), "private sample") {
		t.Fatal(plan)
	}
}
func TestAgentDocument(t *testing.T) {
	e := Event{"user": owner, "kind": "request", "channel": botDM, "text": "resuma a lista aberta", "_screen": Event{"document_kind": "list", "document": "FTEST"}}
	rows, err := selectedHistory(context.Background(), func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
		if identity != "bot_token" || method != "slackLists.items.list" || p["list_id"] != "FTEST" {
			t.Fatal(method, p)
		}
		return Event{"items": []Event{{"id": "R123", "fields": []Event{{"text": "exemplo"}}}}}, nil
	}, e)
	if err != nil || !strings.Contains(base.JSON(rows), "exemplo") {
		t.Fatal(err, rows)
	}
}

func TestHomeDecisionBoundToNotice(t *testing.T) {
	db, _, _ := panelFixture(t)
	if _, err := db.Exec("UPDATE jobs SET status='running' WHERE id=1; INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(42,1,0,1,1,'test')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO task_authorizations(id,job_id,provider_run_id,scope,status,created,expires_at,actor,source,proposal) VALUES(3,1,42,?,'pending',1,?,?,'provider','{}')", nativeScope, store.Now()+300, owner); err != nil {
		t.Fatal(err)
	}
	const ts = "1700000000.000001"
	if _, err := db.Exec("INSERT INTO jobs(event_key,event,kind,status,created,updated,response) VALUES('notice:approval:3',?,'system_notice','done',1,1,'Revisar esta ação')", base.JSON(Event{"channel": botDM, "approval_job": 1, "delivery_ts": ts})); err != nil {
		t.Fatal(err)
	}
	var button Event
	panelDo(t, db, func(tx *sql.Tx) error {
		blocks, err := homeApprovals(tx)
		if err != nil || len(blocks) != 4 {
			t.Fatal(err, blocks)
		}
		row := blocks[3]
		actions := base.Items(row["elements"])
		if len(actions) != 2 {
			t.Fatal(actions)
		}
		button = actions[0]
		button["action_ts"] = slack.Stamp(time.Now())
		return nil
	})
	w := slackWatcher{db: db}
	check := func(key, state string) {
		t.Helper()
		button["block_id"] = key
		w.homeDecision(context.Background(), button)
		var current string
		if err := db.QueryRow("SELECT status FROM task_authorizations WHERE id=3").Scan(&current); err != nil || current != state {
			t.Fatal(err, current)
		}
	}
	check("homeapproval:3:1700000000.000002", "pending")
	check("homeapproval:3:"+ts, "granted")
	button["action_id"] = "home_approval_deny"
	check("homeapproval:3:"+ts, "granted")
}

func TestAgentOptInReview(t *testing.T) {
	db, root, e := panelFixture(t)
	e["text"] = "dupla claude com testes implemente a mudança"
	ts := "1700000002.000000"
	var j *Job
	panelDo(t, db, func(tx *sql.Tx) error {
		if _, err := agentCommand(tx, 1, e); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE jobs SET status='done',response='feito',event=json_set(event,'$.delivery_ts',?) WHERE id=1", ts); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO review_outcomes VALUES(1,'completed')"); err != nil {
			return err
		}
		if err := queueCritique(tx, 1, e, ts, 1); err != nil {
			return err
		}
		var err error
		j, err = claim(tx, store.Now())
		return err
	})
	if j == nil || j.Motor != "codex" {
		t.Fatal(j)
	}
	called := false
	r := Runtime{DB: db, Root: root, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }, Execute: func(ctx context.Context, req engine.Request) (string, string, map[string]int, error) {
		called = true
		if !req.Reader || req.Auto != nil || req.Permission != modeAsk || req.Approve == nil || req.Approve(engine.CodexFile, Event{}) || req.Approve(engine.ClaudeTool, Event{"tool_name": "Write"}) || len(req.Messages) > 0 || req.Session != "" {
			t.Fatal("review controls missing")
		}
		return "review", "ok", nil, nil
	}}
	if _, err := r.perform(context.Background(), *j); err != nil || !called {
		t.Fatal(err, called)
	}
}

func TestProgressLabels(t *testing.T) {
	for _, c := range [][3]string{
		{"tool_use", "Bash · Ver erros do build privado", "Investigar erros de compilação"},
		{"tool_use", "Bash · Conferir build da PR privada", "Conferir compilação da PR"},
		{"tool_use", "Bash · Ver andamento dos testes", "Conferir andamento dos testes"},
		{"tool_use", "Grep · private pattern", "Pesquisar no código"},
		{"tool_use", "Read · private path", "Ler arquivo"},
		{"command_execution", "Shell · go test -race ./...", "Testar concorrência"},
		{"command_execution", "Shell · git diff -- private", "Revisar alterações no código"},
		{"mcp_tool_call", "github · private · private", "Interagir com o GitHub"},
		{"tool_use", "private · private", "Usar integração externa"},
	} {
		if got := progressLabel(c[0], c[1]); got != c[2] {
			t.Errorf("%s: %s", c[1], got)
		}
	}
}
func TestProgressGroups(t *testing.T) {
	db, _, _ := panelFixture(t)
	for i, state := range []string{"completed", "failed", "completed", "completed", "completed", "completed", "completed", "completed", "running"} {
		if _, err := db.Exec("INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,first_seen,updated) VALUES(1,2,?,'tool_use',?,?,1,1)", fmt.Sprint(i), fmt.Sprintf("Bash · Ver build privado %d", i), state); err != nil {
			t.Fatal(err)
		}
	}
	r := Runtime{DB: db}
	plan := r.livePlan(1, 2, "Executando o pedido · 9 etapas registradas")
	tasks := base.Items(plan["tasks"])
	if len(tasks) != 6 || tasks[2].Str("status") != "error" || tasks[3].Str("title") != "Acompanhar compilação · 6 vezes" || tasks[4].Str("status") != "in_progress" || tasks[5].Str("status") != "pending" || strings.Contains(base.JSON(plan), "privado") {
		t.Fatal(plan)
	}
	if !strings.Contains(base.JSON(r.livePlan(1, 2, "Aguardando aprovação")), "Aguardando aprovação") {
		t.Fatal("missing approval")
	}
}

func TestSocketMessageShortcut(t *testing.T) {
	db, root, _ := panelFixture(t)
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	defer func() { slackTeam, botAppID = prevTeam, prevApp }()
	ctx := context.Background()
	posted := make(chan string, 3)
	ts := slack.Stamp(time.Now())
	w := slackWatcher{root: root, db: db, api: func(_ context.Context, identity, method string, p map[string]any) (Event, error) {
		posted <- identity + ":" + method + ":" + fmt.Sprint(p["channel"])
		return Event{"ts": ts}, nil
	}}
	p := Event{"type": "message_action", "team": Event{"id": slackTeam}, "user": Event{"id": owner}, "channel": Event{"id": "CTEST"}, "message": Event{"ts": "1700000000.000002", "thread_ts": "1700000000.000001", "text": "never copy"}, "callback_id": "agent_draft", "trigger_id": "temporary"}
	for _, over := range []Event{{"api_app_id": "AOTHER"}, {"team": Event{"id": "TOTHER"}}, {"user": Event{"id": "UOTHER"}}, {"trigger_id": ""}, {"action_ts": "1700000000.000001"}, {"type": "block_actions"}, {"callback_id": "unknown"}} {
		q := maps.Clone(p)
		maps.Copy(q, over)
		if w.messageShortcut(ctx, q, botAppID) {
			t.Fatal("invalid shortcut")
		}
	}
	if w.messageShortcut(ctx, p, "") || w.messageShortcut(ctx, p, "AOTHER") {
		t.Fatal("missing proof of app")
	}
	for range 2 {
		if !w.messageShortcut(ctx, p, botAppID) {
			t.Fatal("shortcut rejected")
		}
	}
	select {
	case got := <-posted:
		if got != "bot_token:chat.postMessage:"+botDM {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("no DM")
	}
	deadline := time.Now().Add(time.Second)
	for {
		w.mu.Lock()
		n := len(w.recent)
		w.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing request")
		}
		time.Sleep(time.Millisecond)
	}
	b, err := os.ReadFile(filepath.Join(root, "events.log"))
	e, ok := parseEvent(b)
	if err != nil || !ok || e.Str("ts") != ts || eventThread(e) != ts || obj(e["_selected"]).Str("message_ts") != "1700000000.000002" || strings.Contains(string(b), "temporary") || strings.Contains(string(b), "never copy") {
		t.Fatal("bad event")
	}
	var n int
	if db.QueryRow("SELECT count(*) FROM agent_actions").Scan(&n) != nil || n != 1 {
		t.Fatal("duplicate")
	}
}
