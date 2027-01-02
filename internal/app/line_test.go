package app

import (
	"context"
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/event"
)

func TestQueueReasons(t *testing.T) {
	db := fixture(t)
	add := func(id int, conversation, status string, after float64) {
		t.Helper()
		e := base.JSON(Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": conversation, "text": "assunto reservado"})
		if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,status,motor,created,updated,conversation,kind,not_before) VALUES(?,?,?,?,'codex',100,100,?,'request',?)", id, id, e, status, event.BotDM+":"+conversation, after); err != nil {
			t.Fatal(err)
		}
	}
	reasons := func() map[int64]string {
		t.Helper()
		waits, err := queueWaits(db, 1000)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]string{}
		for _, w := range waits {
			out[w.ID] = w.Reason
		}
		return out
	}
	add(1, "a", "running", 0)
	add(2, "a", "pending", 0)
	add(3, "a", "pending", 0)
	add(4, "b", "pending", 0)
	add(5, "c", "retry_wait", 5000)
	got := reasons()
	if got[2] != "espera o #1, da mesma conversa" || got[3] != got[2] || got[4] != "começando" || !strings.HasPrefix(got[5], "nova tentativa às ") {
		t.Fatal(got)
	}
	r := Runtime{DB: db}
	if s := r.behind(event.BotDM + ":a"); s != " · na fila: #2, #3" || r.behind(event.BotDM+":b") == s {
		t.Fatal(s)
	}
	if plan, text := r.agentCard(1, 9, 2, event.BotDM+":a", "Lendo contexto"); plan.Str("title") != "Pedido #1 · 2 etapas · na fila: #2, #3" || text != "Lendo contexto · 2 etapas · na fila: #2, #3" {
		t.Fatal(plan, text)
	}
	if plan, _ := r.agentCard(1, 9, 0, event.BotDM+":z", "Lendo contexto"); plan.Str("title") != "Pedido #1" {
		t.Fatal(plan)
	}
	if _, err := db.Exec("INSERT INTO parallel_jobs VALUES(3,'parallel',1,1);INSERT OR REPLACE INTO config VALUES('workers','1')"); err != nil {
		t.Fatal(err)
	}
	got = reasons()
	if got[3] != "1º da fila, vagas ocupadas: 1" || got[4] != "2º da fila, vagas ocupadas: 1" || r.behind(event.BotDM+":a") != " · na fila: #2" {
		t.Fatal(got)
	}
	var sent []string
	call := func(_ context.Context, method string, p map[string]any) (Event, error) {
		sent = append(sent, method+" "+Event(p).Str("thread_ts")+" "+Event(p).Str("status"))
		return Event{"ok": true}, nil
	}
	if err := r.showWaits(context.Background(), call, 1000); err != nil || len(sent) != 3 || !strings.Contains(sent[1], "setStatus b está na fila: 2º") {
		t.Fatal(sent, err)
	}
	if _, err := db.Exec("INSERT INTO engine_pauses(motor,until_at,known) VALUES('codex',9000,1)"); err != nil {
		t.Fatal(err)
	}
	if got = reasons(); !strings.HasPrefix(got[4], "cota do codex pausada até ") {
		t.Fatal(got)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	text, err := queueText(tx, 1000)
	if err != nil || !strings.Contains(text, "#2 · espera o #1, da mesma conversa · há 15min") || strings.Contains(text, "reservado") {
		t.Fatal(text, err)
	}
}
