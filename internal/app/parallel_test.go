package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

const third = `{"channel":"DBOTDM","kind":"request","user":"UOWNER","ts":"3","thread_ts":"1","text":"mais um"}`

func parallelState(t *testing.T, db *sql.DB, id int64) string {
	t.Helper()
	var s string
	if err := db.QueryRow("SELECT coalesce((SELECT state FROM parallel_jobs WHERE job_id=?),'')", id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// An ephemeral click carries no message object.
func parallelPress(id int64, action string) Event {
	v := fmt.Sprint(id)
	return Event{"type": "block_actions", "team": Event{"id": event.Team}, "api_app_id": event.AppID, "user": Event{"id": event.Owner}, "channel": Event{"id": event.BotDM},
		"container": Event{"type": "message", "channel_id": event.BotDM, "message_ts": "9.1", "is_ephemeral": true}, "response_url": "https://hooks.slack.com/actions/T/1/x",
		"actions": []Event{{"type": "button", "action_id": action, "block_id": "parallel_" + v, "value": v, "action_ts": fmt.Sprint(store.Now())}}}
}

func TestParallelChoice(t *testing.T) {
	prevTeam, prevApp := event.Team, event.AppID
	event.Team, event.AppID = "TTEST", "ATEST"
	defer func() { event.Team, event.AppID = prevTeam, prevApp }()
	ctx := context.Background()
	db := fixture(t)
	writeLog(t, db, first+"\n", true)
	if parallelState(t, db, 1) != "" {
		t.Fatal("pergunta com a thread livre")
	}
	if j := take(t, db); j == nil || j.ID != 1 || j.Parallel {
		t.Fatal("primeiro pedido não iniciou")
	}
	if _, err := db.Exec("INSERT INTO sessions VALUES('DBOTDM:1','codex','thread','0.9')"); err != nil {
		t.Fatal(err)
	}
	writeLog(t, db, first+"\n"+second+"\n", true)
	if parallelState(t, db, 2) != "ask" || take(t, db) != nil {
		t.Fatal("pedido da thread ocupada deve esperar a escolha")
	}
	if parallelClick(ctx, db, parallelPress(2, "parallel_run")); parallelState(t, db, 2) != "ask" || take(t, db) != nil {
		t.Fatal("clique antes da pergunta")
	}
	var sent Event
	r := Runtime{DB: db}
	call := func(_ context.Context, method string, p map[string]any) (Event, error) {
		if method != "chat.postEphemeral" || sent != nil {
			t.Fatalf("chamada inesperada %s", method)
		}
		sent = p
		return Event{"ok": true}, nil
	}
	if err := r.offer(ctx, call); err != nil {
		t.Fatal(err)
	}
	blocks, _ := sent["blocks"].([]Event)
	if sent.Str("channel") != event.BotDM || sent.Str("thread_ts") != "1" || sent.Str("user") != event.Owner || len(blocks) != 2 || blocks[1].Str("block_id") != "parallel_2" ||
		!strings.Contains(sent.Str("text"), "#1") || !strings.Contains(sent.Str("text"), "complemento") || parallelState(t, db, 2) != "asked" {
		t.Fatalf("pergunta incorreta %v", sent)
	}
	sent = nil
	if err := r.offer(ctx, call); err != nil || sent != nil {
		t.Fatal("pergunta repetida")
	}
	for name, change := range map[string]func(Event){
		"terceiro":  func(p Event) { p["user"] = Event{"id": "UOTHER"} },
		"outro app": func(p Event) { p["api_app_id"] = "AOTHER" },
		"canal":     func(p Event) { p["channel"] = Event{"id": "COTHER"}; p["container"].(Event)["channel_id"] = "COTHER" },
		"bloco":     func(p Event) { p["actions"].([]Event)[0]["block_id"] = "parallel_1" },
		"antigo":    func(p Event) { p["actions"].([]Event)[0]["action_ts"] = "100.000000" },
		"ação":      func(p Event) { p["actions"].([]Event)[0]["action_id"] = "approval_grant" },
	} {
		p := parallelPress(2, "parallel_run")
		change(p)
		if ok, _ := parallelClick(ctx, db, p); ok || parallelState(t, db, 2) != "asked" {
			t.Fatalf("clique inválido aceito: %s", name)
		}
	}
	ok, link := parallelClick(ctx, db, parallelPress(2, "parallel_run"))
	if !ok || link != "https://hooks.slack.com/actions/T/1/x" || parallelState(t, db, 2) != "parallel" {
		t.Fatal("escolha não registrada")
	}
	// A second click only removes the question again.
	if ok, _ = parallelClick(ctx, db, parallelPress(2, "parallel_wait")); !ok || parallelState(t, db, 2) != "parallel" {
		t.Fatal("escolha alterada depois de registrada")
	}
	j := take(t, db)
	if j == nil || j.ID != 2 || !j.Parallel || j.Session != "" || j.Since != "" || len(j.Events) != 1 {
		t.Fatalf("pedido paralelo deve rodar em sessão própria %+v", j)
	}
	if !strings.Contains((Runtime{}).prompt(*j, nil, "{}", "", false, false), "PEDIDO PARALELO") {
		t.Fatal("aviso de sessão paralela ausente")
	}

	// The next one chooses to wait and keeps the order of the thread.
	writeLog(t, db, first+"\n"+second+"\n"+third+"\n", true)
	if parallelState(t, db, 3) != "ask" {
		t.Fatal("terceiro pedido sem pergunta")
	}
	if err := r.offer(ctx, call); err != nil || sent == nil {
		t.Fatal("pergunta do terceiro pedido", err)
	}
	if ok, _ = parallelClick(ctx, db, parallelPress(3, "parallel_wait")); !ok || parallelState(t, db, 3) != "wait" || take(t, db) != nil {
		t.Fatal("aguardar deve manter a fila")
	}
	// The parallel request does not hold the thread once the first one ends.
	if _, err := db.Exec("UPDATE jobs SET status='done' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if j = take(t, db); j == nil || j.ID != 3 || j.Parallel || j.Session != "thread" || j.Since != "0.9" {
		t.Fatalf("pedido seguinte deve usar a sessão da thread %+v", j)
	}
}

func TestParallelQuestionClosed(t *testing.T) {
	prevTeam, prevApp := event.Team, event.AppID
	event.Team, event.AppID = "TTEST", "ATEST"
	defer func() { event.Team, event.AppID = prevTeam, prevApp }()
	ctx := context.Background()
	db := fixture(t)
	writeLog(t, db, first+"\n", true)
	take(t, db)
	writeLog(t, db, first+"\n"+second+"\n", true)
	r := Runtime{DB: db}
	refuse := func(context.Context, string, map[string]any) (Event, error) {
		return nil, &slack.Problem{Code: "user_not_in_channel"}
	}
	if err := r.offer(ctx, refuse); err != nil || parallelState(t, db, 2) != "closed" {
		t.Fatal("recusa do Slack deve só manter a espera", err)
	}
	if ok, _ := parallelClick(ctx, db, parallelPress(2, "parallel_run")); !ok || parallelState(t, db, 2) != "closed" || take(t, db) != nil {
		t.Fatal("pergunta encerrada não libera o pedido")
	}

	// The thread got free before the question went out: nothing to ask.
	writeLog(t, db, first+"\n"+second+"\n"+third+"\n", true)
	if _, err := db.Exec("UPDATE jobs SET status='done' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	none := func(context.Context, string, map[string]any) (Event, error) {
		t.Fatal("pergunta com a thread livre")
		return nil, nil
	}
	if err := r.offer(ctx, none); err != nil || parallelState(t, db, 3) != "closed" {
		t.Fatal("pergunta pendente deve ser encerrada", err)
	}
}

func TestParallelSessionKept(t *testing.T) {
	db := fixture(t)
	writeLog(t, db, first+"\n", true)
	take(t, db)
	writeLog(t, db, first+"\n"+second+"\n", true)
	if _, err := db.Exec(`UPDATE parallel_jobs SET state='parallel';
 INSERT INTO sessions VALUES('DBOTDM:1','codex','thread','0.9');
 INSERT INTO job_runs(id,job_id,session_id,worker,started,heartbeat,stage) VALUES(7,2,'own',0,0,0,'test');
 UPDATE jobs SET status='retry_wait',error='quota' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if j := take(t, db); j == nil || j.ID != 2 || !j.Parallel || j.Session != "own" {
		t.Fatalf("retomada do pedido paralelo deve manter a própria sessão %+v", j)
	}
}
