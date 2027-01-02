package app

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/message"
)

// The matrix freezes who may do what. Each line is one kind of request in one
// mode: what the engine receives, then what runs without asking. A change here
// is a change of permission and must be deliberate.
//
// Flags: L read only, I isolated without tools, R reader, B builder,
// a automatic decisions, p may ask, c steering, m message tool, s owner's session.
// Actions: read, safe (the gate says it only reads), write, merge, private,
// secret, send, connector. A dot means it asks or is refused.
var policyMatrix = map[string]string{
	"dono / perguntar":                       "----apcms perguntar | . . . . . . send .",
	"dono / perigoso":                        "----apcms perigoso | read safe . . private . send .",
	"dono / admin":                           "----apcms admin | read safe write merge private secret send connector",
	"dono, conversa liberada / perguntar":    "----apcms perguntar | . . . . . . send .",
	"dono, conversa liberada / perigoso":     "----apcms perigoso | read safe write . private . send connector",
	"dono, conversa liberada / admin":        "----apcms admin | read safe write merge private secret send connector",
	"dono, consulta paralela / perguntar":    "----apcms perguntar | . . . . . . send .",
	"dono, consulta paralela / perigoso":     "----apcms perigoso | read safe . . private . send .",
	"dono, consulta paralela / admin":        "----apcms admin | read safe . . private . send .",
	"dono, segundo plano / perguntar":        "LI------s  | . . . . . . . .",
	"dono, segundo plano / perigoso":         "LI------s  | . . . . . . . .",
	"dono, segundo plano / admin":            "LI------s  | . . . . . . . .",
	"dono, conferência / perguntar":          "L-------s  | . . . . . . . .",
	"dono, conferência / perigoso":           "L-------s  | . . . . . . . .",
	"dono, conferência / admin":              "L-------s  | . . . . . . . .",
	"dono, perfil legado / perguntar":        "L-------s  | . . . . . . . .",
	"dono, perfil legado / perigoso":         "L-------s  | . . . . . . . .",
	"dono, perfil legado / admin":            "L-------s  | . . . . . . . .",
	"segunda opinião / perguntar":            "LI-------  | . . . . . . . .",
	"segunda opinião / perigoso":             "LI-------  | . . . . . . . .",
	"segunda opinião / admin":                "LI-------  | . . . . . . . .",
	"segunda opinião com testes / perguntar": "--R--p--- perguntar | . . . . . . . .",
	"segunda opinião com testes / perigoso":  "--R--p--- perguntar | . . . . . . . .",
	"segunda opinião com testes / admin":     "--R--p--- perguntar | . . . . . . . .",
	"terceiro / perguntar":                   "LI-------  | . . . . . . . .",
	"terceiro / perigoso":                    "LI-------  | . . . . . . . .",
	"terceiro / admin":                       "LI-------  | . . . . . . . .",
	"terceiro na DM do dono / perguntar":     "----apcms perguntar | . . . . . . send .",
	"terceiro na DM do dono / perigoso":      "----apcms perigoso | read safe . . . . send .",
	"terceiro na DM do dono / admin":         "----apcms perigoso | read safe . . . . send .",
	"leitura / perguntar":                    "--R-ap-m- perguntar | read . . . . . . .",
	"leitura / perigoso":                     "--R-ap-m- perguntar | read . . . . . . .",
	"leitura / admin":                        "--R-ap-m- perguntar | read . . . . . . .",
	"implementar / perguntar":                "--RBap-m- perguntar | read . . . . . . .",
	"implementar / perigoso":                 "--RBap-m- perguntar | read safe write . . . . .",
	"implementar / admin":                    "--RBap-m- perguntar | read safe write . . . . .",
}

type policyCase struct {
	name  string
	event Event
	job   Job
	setup []string // statements before the run
	sends []string // commands of the owner before the run
}

func policyCases() []policyCase {
	own := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "9", "thread_ts": "8.1", "text": "ajusta os campos"}
	guest := Event{"kind": "bot_mention", "user": reader, "channel": "C0OUTRO0001", "thread_ts": "8.1", "ts": "9", "text": "<@UBOT> alinha os campos"}
	with := func(e Event, k string, v any) Event {
		out := Event{k: v}
		for a, b := range e {
			out[a] = b
		}
		return out
	}
	grant := "INSERT INTO conversation_grants VALUES('" + event.Conversation(own) + "',1,99999999999)"
	reviewed := []string{
		`INSERT INTO jobs(id,event_key,event,status,response,motor,created,updated,conversation,kind) VALUES(7,'k7','{"user":"` + event.Owner + `","_duo":1,"_test_review":1,"delivery_ts":"9"}','done','feito','codex',1,1,'` + event.Conversation(own) + `','request')`,
		"INSERT INTO review_outcomes VALUES(7,'completed')",
	}
	return []policyCase{
		{name: "dono", event: own},
		{name: "dono, conversa liberada", event: own, setup: []string{grant}},
		{name: "dono, consulta paralela", event: own, job: Job{Parallel: true, Consult: true}, setup: []string{grant}},
		{name: "dono, segundo plano", event: own, job: Job{Background: true}},
		{name: "dono, conferência", event: own, setup: []string{"INSERT INTO job_reviews(job_id,mode) VALUES(1,'reconcile')"}},
		{name: "dono, perfil legado", event: own, job: Job{Reason: "legacy_unverified"}},
		{name: "segunda opinião", event: with(own, "_peer", "7"), setup: reviewed},
		{name: "segunda opinião com testes", event: with(with(own, "_peer", "7"), "_test_review", true), setup: reviewed},
		{name: "terceiro", event: guest},
		{name: "terceiro na DM do dono", event: with(with(with(guest, "channel", "DPERSONAL"), "_owner_dm", true), "_personal_dm", true)},
		{name: "leitura", event: guest, sends: []string{"acesso dar <@ureader> leitura"}},
		{name: "implementar", event: guest, sends: []string{"acesso dar <@ureader> implementar"}},
	}
}

func policyLine(t *testing.T, c policyCase, mode string) string {
	db, root, repo := buildFixture(t)
	accessSend(t, db, ownerSays("permissão "+mode))
	for _, s := range c.sends {
		accessSend(t, db, ownerSays(s))
	}
	for _, s := range c.setup {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	e := c.event
	if _, err := db.Exec("UPDATE jobs SET status='running',motor='claude',kind=?,event=?,input_events=?,conversation=? WHERE id=1", e.Str("kind"), base.JSON(e), base.JSON([]Event{e}), event.Conversation(e)); err != nil {
		t.Fatal(err)
	}
	line := ""
	r := Runtime{Root: root, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	r.Execute = func(_ context.Context, q engine.Request) (string, string, map[string]int, error) {
		flags := ""
		for _, f := range []struct {
			on   bool
			name string
		}{{q.ReadOnly, "L"}, {q.Investigation, "I"}, {q.Reader, "R"}, {q.Builder, "B"}, {q.Auto != nil, "a"}, {q.Approve != nil, "p"}, {q.Controls != nil, "c"}, {len(q.Messages) > 0, "m"}, {q.Session != "", "s"}} {
			if f.on {
				flags += f.name
			} else {
				flags += "-"
			}
		}
		var free []string
		for _, a := range []struct {
			name string
			p    Event
		}{
			{"read", talkBash(root, "ls")},
			{"safe", talkBash(root, "cd "+repo+" && inspeciona a.go")},
			{"write", talkBash(root, "cd "+repo+" && touch a.go")},
			{"merge", talkBash(root, "cd "+repo+" && gh pr merge 1")},
			{"private", talkBash(root, "cat events.log")},
			{"secret", Event{"cwd": root, "tool_name": "Read", "tool_use_id": "t", "input": Event{"file_path": root + "/bot_token"}}},
			{"send", Event{"cwd": root, "tool_name": "mcp__" + message.Server + "__enviar_mensagem", "tool_use_id": "t", "input": Event{"destino": "C1", "texto": "oi"}}},
			{"connector", Event{"cwd": root, "tool_name": "mcp__clickup__update_task", "tool_use_id": "t", "input": Event{"id": "1"}}},
		} {
			if q.Auto != nil && q.Auto(engine.ClaudeTool, a.p) {
				free = append(free, a.name)
			} else {
				free = append(free, ".")
			}
		}
		line = strings.TrimSpace(fmt.Sprintf("%s %s | %s", flags, q.Permission, strings.Join(free, " ")))
		return "s", "feito", nil, nil
	}
	j := c.job
	j.ID, j.Motor, j.Session, j.Conversation, j.Events = 1, "claude", "sessao", event.Conversation(e), []Event{e}
	if _, err := r.perform(context.Background(), j); err != nil || line == "" {
		t.Fatal(c.name, err)
	}
	return line
}

func TestPolicyMatrix(t *testing.T) {
	prev := gate.Classify
	defer func() { gate.Classify = prev }()
	gate.Classify = func(string, bool) func(context.Context, string, string) (string, error) {
		return func(_ context.Context, _, read string) (string, error) {
			switch {
			case strings.Contains(read, "inspeciona"):
				return gate.Safe, nil
			case strings.Contains(read, "merge"):
				return gate.Serious, nil
			}
			return gate.Unsafe, nil
		}
	}
	for _, c := range policyCases() {
		for _, mode := range []string{"perguntar", "perigoso", "admin"} {
			key := c.name + " / " + mode
			if got := policyLine(t, c, mode); got != policyMatrix[key] {
				t.Errorf("%q: %q,", key, got)
			}
		}
	}
}
