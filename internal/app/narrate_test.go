package app

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func TestNarrator(t *testing.T) {
	say := func(blocks ...any) Event {
		return Event{"type": "assistant", "message": map[string]any{"content": blocks}}
	}
	text := func(s string) any { return map[string]any{"type": "text", "text": s} }
	tool := func(name string, in map[string]any) any {
		return map[string]any{"type": "tool_use", "id": "a", "name": name, "input": in}
	}
	n := &narrator{open: true}
	for _, c := range []struct {
		v    Event
		want string
	}{
		{Event{"type": "system"}, idleStatus},
		{say(text("Validando o build.\nDetalhe"), tool("Bash", map[string]any{"command": "x", "description": "Rodar os testes"})), "Validando o build. · Rodar os testes"},
		{say(tool("Edit", map[string]any{"file_path": "/a/b/proxy.go"})), "Validando o build. · editando proxy.go"},
		{say(tool("mcp__x__list_tasks", nil)), "Validando o build. · usando list tasks"},
		{say(text("Enviando as branches")), "Enviando as branches"},
		{Event{"type": "item.started", "item": map[string]any{"type": "command_execution", "id": "a"}}, "Enviando as branches · rodando um comando"},
		{say(text("<murilinho_context_v1>{}</murilinho_context_v1>")), "Enviando as branches · rodando um comando"},
	} {
		if n.hear(c.v); true {
			if got, _ := n.current(); got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
		}
	}
	secret := strings.Repeat("aB3", 8)
	if n.hear(say(text("usando token=" + secret))); true {
		if got, _ := n.current(); strings.Contains(got, secret) {
			t.Fatal("leaked secret")
		}
	}
	n.open = false
	if got, _ := n.current(); got != busyStatus {
		t.Fatal("details in a thread other people read", got)
	}
	n.wait("aguardando")
	if got, _ := n.current(); got != "aguardando" {
		t.Fatal(got)
	}

	var mu sync.Mutex
	var sent []string
	n = &narrator{open: true, every: time.Millisecond, set: func(s string) { mu.Lock(); sent = append(sent, s); mu.Unlock() }}
	stop := n.start()
	time.Sleep(20 * time.Millisecond)
	n.hear(say(text("Lendo")))
	time.Sleep(50 * time.Millisecond)
	stop()
	n.hear(say(text("Tarde demais")))
	time.Sleep(10 * time.Millisecond)
	if strings.Join(sent, "|") != idleStatus+"|Lendo" {
		t.Fatal(sent)
	}
}

// The thread keeps no used approval, whichever way it was decided.
func TestSettleApprovals(t *testing.T) {
	db, dir, _ := panelFixture(t)
	r := Runtime{Root: dir, DB: db}
	add := func(aid int64, status, source string) {
		if _, err := db.Exec("INSERT INTO task_authorizations(id,job_id,proposal,scope,status,created,expires_at,actor,source) VALUES(?,1,'{}',?,?,?,?,?,?)", aid, approval.ToolScope, status, store.Now(), store.Now()+60, event.Owner, source); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO jobs(event_key,event,status,created,updated,kind) VALUES('notice:approval:'||?,?,'done',1,1,'system_notice')", aid, base.JSON(Event{"channel": event.BotDM, "thread_ts": "1.1", "delivery_ts": "9." + string(rune('0'+aid)), "approval_id": aid, "approval_job": 1, "_tidy": true})); err != nil {
			t.Fatal(err)
		}
	}
	add(1, "consumed", "slack")
	add(2, "consumed", "panel")
	add(3, "revoked", "provider")
	add(4, "denied", "slack")
	add(5, "consumed", approval.RunSource)
	add(6, "consumed", approval.TalkSource)
	add(7, "pending", "provider")
	add(8, "expired", "provider")
	got := map[string]string{}
	fail := true
	for range 12 {
		if err := r.settle(context.Background(), func(_ context.Context, _, method string, p map[string]any) (Event, error) {
			ts := Event(p).Str("ts")
			if ts == "9.1" && fail {
				fail = false
				return nil, &slack.Problem{Code: "ratelimited"}
			}
			if got[ts] != "" {
				t.Fatal("twice", ts)
			}
			got[ts] = method + " " + Event(p).Str("text")
			if ts == "9.2" {
				return nil, &slack.Problem{Code: "message_not_found"}
			}
			return Event{"ok": true}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("UPDATE jobs SET event=json_set(event,'$._settle_after',0) WHERE json_extract(event,'$._settle_after')>0"); err != nil {
			t.Fatal(err)
		}
	}
	for ts, want := range map[string]string{"9.1": "chat.delete ", "9.2": "chat.delete ", "9.3": "chat.delete ", "9.4": "chat.update Ação bloqueada", "9.5": "chat.delete ", "9.6": "chat.update Conversa liberada", "9.7": "", "9.8": ""} {
		if !strings.HasPrefix(got[ts], want) || want == "" && got[ts] != "" {
			t.Errorf("%s: %q", ts, got[ts])
		}
	}
}

// Releasing the conversation by message also answers the pending approval.
func TestReleaseAnswersPendingApproval(t *testing.T) {
	for _, covered := range []bool{true, false} {
		db, dir, _ := panelFixture(t)
		if _, err := db.Exec("UPDATE jobs SET status='running',motor='claude'; INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(2,1,0,1,1,'test')"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		r := Runtime{Root: dir, DB: db}
		done := make(chan bool, 1)
		go func() { done <- approval.Ask(ctx, db, 1, 2, engine.ClaudeTool, talkBash(dir, "touch a")) }()
		go r.follow(ctx, Job{ID: 1, Conversation: "C1:1.1"}, 2, func() bool { return covered })
		time.Sleep(1300 * time.Millisecond)
		select {
		case <-done:
			t.Fatal("answered before the release")
		default:
		}
		panelDo(t, db, func(tx *sql.Tx) error { return gate.ReleaseTalk(tx, "C1:1.1") })
		if got := <-done; got != covered {
			t.Fatal(got)
		}
		cancel()
	}
}

// A thread other people read gets only a private pointer to the approval.
func TestApprovalPointer(t *testing.T) {
	db, dir, _ := panelFixture(t)
	r := Runtime{Root: dir, DB: db}
	if _, err := db.Exec("INSERT INTO jobs(event_key,event,status,created,updated,kind) VALUES('notice:approval:5',?,'done',?,1,'system_notice')", base.JSON(Event{"channel": event.BotDM, "delivery_ts": "9.1", "approval_job": 1}), store.Now()); err != nil {
		t.Fatal(err)
	}
	var calls []string
	r.point(context.Background(), func(_ context.Context, _, method string, p map[string]any) (Event, error) {
		calls = append(calls, method)
		if method == "chat.postEphemeral" && (p["user"] != event.Owner || p["channel"] != "C0OUTRO0001" || p["thread_ts"] != "3.1" || strings.Contains(Event(p).Str("text"), "comando")) {
			t.Error(p)
		}
		return Event{"ok": true, "permalink": "https://x.slack.com/a"}, nil
	}, Event{"channel": "C0OUTRO0001", "ts": "3.1"}, 1, 0)
	if strings.Join(calls, " ") != "chat.getPermalink chat.postEphemeral" {
		t.Fatal(calls)
	}
}

func TestWaitGuidance(t *testing.T) {
	r := Runtime{Root: t.TempDir()}
	for _, motor := range []string{"claude", "codex"} {
		for _, mode := range []string{"normal", "background", "readonly", "resume"} {
			j := Job{Motor: motor, Events: []Event{{"kind": "request", "user": event.Owner}}, Background: mode == "background"}
			if mode == "resume" {
				j.Reason = "resume"
			}
			p := r.prompt(j, nil, "{}", "", false, mode == "readonly")
			for _, rule := range []string{"estado atual da operação", "eventos ou acompanhamento nativo", "ProgressDeadlineExceeded", "intervalo adaptativo", "Nunca repita uma mutação", "sem autorização explícita"} {
				if !strings.Contains(p, rule) {
					t.Fatalf("%s/%s: missing %s", motor, mode, rule)
				}
			}
			want := mode == "normal" || mode == "resume"
			if strings.Contains(p, "próxima verificação") != want || strings.Contains(p, narratePrompt) != want {
				t.Fatalf("%s/%s: unexpected narration mode", motor, mode)
			}
		}
	}
}

// The history reader writes to the event while the status is being sent.
func TestNarrateDoesNotShareEvent(t *testing.T) {
	e := Event{"channel": "D1", "ts": "1.0"}
	n := Runtime{Root: t.TempDir()}.narrate(e) // no token: nothing leaves the machine
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2000 {
			n.set(idleStatus)
		}
	}()
	for writing := true; writing; {
		select {
		case <-done:
			writing = false
		default:
			e["_context_access"] = "bot"
		}
	}
}
