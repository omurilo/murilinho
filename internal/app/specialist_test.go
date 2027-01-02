package app

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"murilinho/internal/access"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/message"
	"murilinho/internal/models"
	"murilinho/internal/reminder"
	"murilinho/internal/works"
)

type deskCase struct {
	*testing.T
	db   *sql.DB
	root string
	e    Event
	job  int64
}

func deskFixture(t *testing.T) *deskCase {
	t.Helper()
	db, root, e := panelFixture(t)
	return &deskCase{T: t, db: db, root: root, e: e, job: 1}
}

func (c *deskCase) desk() *works.Desk {
	return &works.Desk{DB: c.db, Root: c.root, Job: c.job, Conversation: event.Conversation(c.e), Requester: c.e.Str("user"), Reminder: c.e.Has("_reminder")}
}

// does expects the tool to work and returns its answer; refuses expects not.
func (c *deskCase) does(tool string, in Event) string {
	c.Helper()
	out, err := c.desk().Handle(context.Background(), tool, in)
	if err != nil {
		c.Fatal(tool, in, err)
	}
	return out
}
func (c *deskCase) refuses(tool string, in Event, why string) {
	c.Helper()
	if out, err := c.desk().Handle(context.Background(), tool, in); err == nil || !strings.Contains(err.Error(), why) {
		c.Fatal(tool, in, out, err)
	}
}
func (c *deskCase) now() *works.Work { return c.desk().Current() }
func step(action, phase, text string) Event {
	return Event{"acao": action, "fase": phase, "texto": text}
}
func planOf(extra Event) Event {
	out := Event{"resumo": "corrigir o filtro", "passos": []any{"mudar filtro.go", "rodar os testes"}}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

const pullURL = "https://github.com/acme/loja/pull/7"

func TestSpecialistCommand(t *testing.T) {
	c := deskFixture(t)
	say := func(name string) string {
		t.Helper()
		out := ""
		panelDo(t, c.db, func(tx *sql.Tx) (err error) {
			out, err = specialistCommand(tx, c.root, c.job, c.e, name)
			return err
		})
		return out
	}
	if out := say("operador"); !strings.Contains(out, "dentro da thread") {
		t.Fatal(out)
	}
	c.e["thread_ts"] = "0.5"
	if out := say("nenhum"); !strings.Contains(out, "Nenhum trabalho") {
		t.Fatal(out)
	}
	say("operador")
	// The choice of the owner holds against the one of the engine.
	c.refuses(works.ToolOpen, Event{"especialista": "desenvolvedor", "titulo": "Subir"}, "escolheu o especialista operador")
	c.does(works.ToolOpen, Event{"especialista": "operador", "titulo": "Subir"})
	if out := say("revisor"); !strings.Contains(out, "próximo pedido") || c.now().Name != "revisor" {
		t.Fatal(out)
	}
	if out := say(""); !strings.Contains(out, "Nesta thread: Revisor · 1 de 5") {
		t.Fatal(out)
	}
	if say("nenhum"); c.now() != nil {
		t.Fatal("still open")
	}
	for text, want := range map[string]string{"especialista": "specialist", "especialistas": "specialist", "especialista operador": "specialist", "especialista em redes, o que acha?": "", "modelo planejamento fable sempre": "planmodel", "modelo subagentes sonnet": "submodel", "modelo opus": "model"} {
		if key, _ := matchCommand(text); key != want {
			t.Fatal(text, key)
		}
	}
}

// The engine answers in the middle of the work: it gets one more turn.
func TestSettle(t *testing.T) {
	for name, tc := range map[string]struct {
		second string
		fail   error
		want   string
		wait   bool
	}{
		"continua": {second: "terminei tudo", want: "terminei tudo"},
		"mantém":   {second: "MANTER.", want: "primeira", wait: true},
		"falha":    {fail: engine.Failure("engine_closed"), want: "primeira"},
	} {
		t.Run(name, func(t *testing.T) {
			c := deskFixture(t)
			if _, err := c.db.Exec("UPDATE jobs SET status='running',motor='claude'"); err != nil {
				t.Fatal(err)
			}
			calls := 0
			r := Runtime{Root: c.root, DB: c.db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
			r.Execute = func(_ context.Context, req engine.Request) (string, string, map[string]int, error) {
				calls++
				if calls == 1 {
					if !strings.Contains(req.Prompt, "Especialistas:") || !strings.Contains(req.Agents, works.Reviewer) || !slices.Contains(req.ReadAgents, works.Reviewer) || !slices.Contains(req.ReadAgents, works.Planner) || req.Shown == nil {
						t.Error("prompt")
					}
					c.does(works.ToolOpen, Event{"especialista": "operador", "titulo": "Subir"})
					return "s1", "primeira", map[string]int{"output_tokens": 2}, nil
				}
				if req.Session != "s1" || !strings.Contains(req.Prompt, "AVISO DO CONTROLADOR") {
					t.Error("second turn", req.Session)
				}
				if tc.wait {
					c.does(works.ToolPhase, step("esperar_outro", "", "janela às 20h"))
				}
				return "s1", tc.second, map[string]int{"output_tokens": 3}, tc.fail
			}
			out, err := r.perform(context.Background(), Job{ID: 1, Motor: "claude", Conversation: event.Conversation(c.e), Events: []Event{c.e}})
			if err != nil || calls != 2 || !strings.HasPrefix(out, tc.want+"\n\n_Operador · 1 de 4, planejar") {
				t.Fatal(calls, out, err)
			}
			if strings.Contains(out, "esperando outra pessoa") != tc.wait {
				t.Fatal(out)
			}
			var usage string
			if c.db.QueryRow("SELECT usage_json FROM job_runs").Scan(&usage) != nil || !strings.Contains(usage, "5") && tc.fail == nil {
				t.Fatal(usage)
			}
		})
	}
}

// A question in a thread with an open work is just answered.
func TestQuestionLeavesWorkAlone(t *testing.T) {
	c := deskFixture(t)
	c.does(works.ToolOpen, Event{"especialista": "operador", "titulo": "Subir"})
	e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": "que horas são?", "ts": "2", "thread_ts": event.Thread(c.e)}
	if _, err := c.db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(2,'k2',?,'request',?,'running','claude',1,1)", base.JSON(e), event.Conversation(e)); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r := Runtime{Root: c.root, DB: c.db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	r.Execute = func(_ context.Context, req engine.Request) (string, string, map[string]int, error) {
		calls++
		if !strings.Contains(req.Prompt, "TRABALHO ABERTO NESTA THREAD") {
			t.Error("prompt")
		}
		return "s1", "dez e meia", nil, nil
	}
	if out, err := r.perform(context.Background(), Job{ID: 2, Motor: "claude", Conversation: event.Conversation(e), Events: []Event{e}}); err != nil || calls != 1 || out != "dez e meia" {
		t.Fatal(calls, out, err)
	}
}

func TestWorkCard(t *testing.T) {
	c := deskFixture(t)
	c.does(works.ToolOpen, Event{"especialista": "operador", "titulo": "Subir a loja"})
	c.does(works.ToolPlan, planOf(nil))
	if _, err := c.db.Exec("INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,first_seen,updated) VALUES(1,1,'a','tool_use','Bash','running',1,1)"); err != nil {
		t.Fatal(err)
	}
	plan, _ := (Runtime{DB: c.db, Root: c.root}).agentCard(1, 1, 1, event.Conversation(c.e), "Executando IA")
	tasks := base.Items(plan["tasks"])
	if !strings.HasPrefix(plan.Str("title"), "Operador · Subir a loja") || len(tasks) != 4 || tasks[0].Str("status") != "complete" || tasks[1].Str("status") != "in_progress" || tasks[2].Str("status") != "pending" {
		t.Fatal(plan)
	}
}

// Someone who only has the works cannot use the other tools.
func TestWorksOnlyTools(t *testing.T) {
	c := deskFixture(t)
	k := c.desk()
	k.Access = access.Read
	m := message.Messenger{DB: c.db, Works: k, OnlyWork: true}
	for _, tool := range []string{message.Send, message.Find, message.Delete, reminder.Set, reminder.List} {
		if _, err := m.Handle(context.Background(), 1, Event{"tool": tool, "input": Event{}}); err == nil || !strings.Contains(err.Error(), "indisponível") {
			t.Fatal(tool, err)
		}
	}
}

func TestHelperModels(t *testing.T) {
	for slot, want := range map[string]string{models.Subagents: "dos subagentes", models.Planners: "do planejamento"} {
		for _, motor := range []string{"claude", "codex"} {
			if who, _ := models.HelperWords(motor + slot); who != want || models.Engine(motor+slot) != motor {
				t.Fatal(motor, slot)
			}
		}
	}
}

// The works learn the state of a PR from what GitHub answers.
func TestPullState(t *testing.T) {
	checks := func(state string, check Event) Event {
		return Event{"state": state, "statusCheckRollup": []any{check}}
	}
	for name, c := range map[string]struct {
		pr   Event
		want works.Pull
	}{
		"sem leitura": {nil, works.Pull{}},
		"falhou":      {checks("OPEN", Event{"conclusion": "FAILURE"}), works.Pull{State: "OPEN", Failed: true}},
		"rodando":     {checks("OPEN", Event{"state": "PENDING"}), works.Pull{State: "OPEN", Running: true}},
		"passou":      {checks("OPEN", Event{"conclusion": "SUCCESS"}), works.Pull{State: "OPEN"}},
		"mergeada":    {Event{"state": "MERGED"}, works.Pull{State: "MERGED"}},
		"fechada":     {Event{"state": "CLOSED"}, works.Pull{State: "CLOSED"}},
	} {
		if got := pullOf(c.pr); got != c.want {
			t.Error(name, got)
		}
	}
}
