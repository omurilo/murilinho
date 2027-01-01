package app

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

type deskCase struct {
	*testing.T
	db   *sql.DB
	root string
	e    Event
	pr   Event
	job  int64
}

func deskFixture(t *testing.T) *deskCase {
	t.Helper()
	db, root, e := panelFixture(t)
	return &deskCase{T: t, db: db, root: root, e: e, job: 1}
}

func (c *deskCase) desk() *workDesk {
	return &workDesk{db: c.db, root: c.root, motor: "claude", job: c.job, origin: c.e, readPR: func(context.Context, string) Event { return c.pr }}
}

// does expects the tool to work and returns its answer; refuses expects not.
func (c *deskCase) does(tool string, in Event) string {
	c.Helper()
	out, err := c.desk().handle(context.Background(), tool, in)
	if err != nil {
		c.Fatal(tool, in, err)
	}
	return out
}
func (c *deskCase) refuses(tool string, in Event, why string) {
	c.Helper()
	if out, err := c.desk().handle(context.Background(), tool, in); err == nil || !strings.Contains(err.Error(), why) {
		c.Fatal(tool, in, out, err)
	}
}
func (c *deskCase) now() *work { return c.desk().current() }
func (c *deskCase) at(status, phase string) {
	c.Helper()
	w := c.now()
	if w == nil || w.status != status || w.active() == nil || w.active().name != phase {
		c.Fatalf("esperava %s em %s: %s", status, phase, base.JSON(w.state()))
	}
}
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

func checks(state, conclusion string) Event {
	return Event{"state": state, "statusCheckRollup": []any{Event{"conclusion": conclusion}}}
}

func TestBuiltinSpecialists(t *testing.T) {
	list, problems := specialists(t.TempDir())
	if len(problems) != 0 || len(list) != 5 {
		t.Fatal(list, problems)
	}
	for _, s := range list {
		if s.guide == "" || s.when == "" || len(s.phases) < 4 {
			t.Fatal(s.name)
		}
	}
	// Only the owner operates, and only who may build gets a developer.
	for access, want := range map[string]string{"": "desenvolvedor investigador revisor arquiteto operador", capBuild: "desenvolvedor investigador revisor arquiteto", capRead: "investigador revisor arquiteto"} {
		var got []string
		for _, s := range list {
			if s.allows(access) {
				got = append(got, s.name)
			}
		}
		if strings.Join(got, " ") != want {
			t.Fatal(access, got)
		}
	}
}

func TestProfileSpecialists(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "especialistas")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"revisor.md": "# revisor\nquando: revisar do nosso jeito\n- ler | Ler | o que muda | texto\n\nUse a regra da casa.",
		"dados.md":   "# dados\nquando: consultar o armazém\nacesso: escrita\ndelegado: leitura\n- medir | Medir | números | texto\n",
		"ruim.md":    "# ruim\nquando: x\n- medir | Medir | números | adivinhado\n",
		"vazio.md":   "# vazio\nquando: x\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	list, problems := specialists(root)
	if len(list) != 6 || len(problems) != 2 {
		t.Fatal(len(list), problems)
	}
	own, _ := findSpecialist(root, "revisor")
	added, _ := findSpecialist(root, "dados")
	// Silence about access means reading, for the owner alone.
	if own.when != "revisar do nosso jeito" || !own.reads || own.delegated != "" || own.guide != "Use a regra da casa." || added.reads || !added.allows(capRead) {
		t.Fatal(own, added)
	}
}

func TestDeveloperWork(t *testing.T) {
	c := deskFixture(t)
	c.refuses(workPhase, step("concluir", "planejar", "x"), "Não há trabalho aberto")
	if out := c.does(workOpen, Event{"especialista": "desenvolvedor", "titulo": "Corrigir o filtro"}); !strings.Contains(out, "Fase atual: planejar") || !strings.Contains(out, "subagentes") {
		t.Fatal(out)
	}
	c.at(workRunning, "planejar")
	c.refuses(workPhase, step("concluir", "planejar", "pensei"), workPlan)
	if out := c.does(workPlan, planOf(nil)); !strings.Contains(out, "Siga direto") {
		t.Fatal(out)
	}
	c.at(workRunning, "implementar")
	c.refuses(workPhase, step("concluir", "validar", "x"), "A fase atual é implementar")
	c.refuses(workPhase, step("concluir", "implementar", "usei "+"ghp_"+strings.Repeat("a1", 15)), "credencial")
	long := "mudei /tmp/projetos/uma-pasta-bem-comprida/servico/interno/aplicacao/filtro/regras.go, senha=abc123" // ggignore
	c.does(workPhase, step("andamento", "implementar", long))
	if got := c.now().active().evidence; !strings.Contains(got, "/filtro/regras.go") || strings.Contains(got, "abc123") {
		t.Fatal(got)
	}
	c.does(workPhase, step("concluir", "implementar", "commit 1a2b3c"))
	c.does(workPhase, step("concluir", "validar", "12 testes"))

	// The reviewer has to run in this phase, after this round of changes.
	c.refuses(workPhase, step("concluir", "revisar", "sem achados"), "não rodou")
	c.desk().refuse(claudeTool, Event{"tool_name": "Agent", "input": Event{"subagent_type": reviewAgent}})
	c.does(workPhase, step("voltar", "implementar", "a revisão achou um vazamento"))
	c.at(workRunning, "implementar")
	if p := c.now().active(); p.rounds != 1 || p.evidence != "" {
		t.Fatal(p)
	}
	time.Sleep(2 * time.Millisecond)
	c.does(workPhase, step("concluir", "implementar", "commit 4d5e6f"))
	c.does(workPhase, step("concluir", "validar", "13 testes"))
	c.refuses(workPhase, step("concluir", "revisar", "sem achados"), "não rodou")
	c.desk().refuse(claudeTool, Event{"tool_name": "Agent", "input": Event{"subagent_type": reviewAgent}})
	c.does(workPhase, step("concluir", "revisar", "sem achados"))

	c.refuses(workPhase, step("concluir", "pr", "abri a PR"), "link")
	c.pr = checks("OPEN", "FAILURE")
	c.refuses(workPhase, step("concluir", "pr", pullURL), "CI da PR falhou")
	c.pr = Event{"state": "OPEN", "statusCheckRollup": []any{Event{"state": "PENDING"}}}
	c.refuses(workPhase, step("concluir", "pr", pullURL), "ainda está rodando")
	c.pr = checks("OPEN", "SUCCESS")
	c.does(workPhase, step("concluir", "pr", pullURL))
	c.refuses(workPhase, step("concluir", "entregar", pullURL), "ainda não foi mergeada")
	c.pr = nil
	c.refuses(workPhase, step("concluir", "entregar", pullURL), "Não consegui conferir")
	c.does(workPhase, step("esperar_dono", "entregar", "ok para mergear "+pullURL))
	c.at(workOwner, "entregar")
	c.pr = Event{"state": "MERGED"}
	if out := c.does(workPhase, step("concluir", "entregar", pullURL)); !strings.Contains(out, "terminado") {
		t.Fatal(out)
	}
	if c.now() != nil {
		t.Fatal("still open")
	}
	w, err := readWork(c.db, "WHERE id=1")
	if err != nil || w.status != workDone {
		t.Fatal(w, err)
	}
	// What was read by the controller is told apart from what was declared.
	for _, p := range w.phases {
		if want := panelIn(p.name, "planejar", "revisar", "pr", "entregar"); p.state != "done" || p.checked != want {
			t.Fatal(p)
		}
	}
}

// Without an answer from the source the PR phase closes as declared.
func TestPullUnavailable(t *testing.T) {
	c := deskFixture(t)
	if ok, err := c.desk().verify(context.Background(), phase{proof: proofPR}, pullURL); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestPlanAsks(t *testing.T) {
	for name, extra := range map[string]Event{
		"dúvida":    {"duvidas": []any{"qual dos dois campos vale?"}},
		"sem volta": {"sem_volta": []any{"apaga a tabela antiga"}},
		"pedido":    {"quer_ver": true},
		"cautela":   {"incerteza": "mexe no fluxo de login"},
	} {
		t.Run(name, func(t *testing.T) {
			c := deskFixture(t)
			c.does(workOpen, Event{"especialista": "desenvolvedor", "titulo": "Trocar o login"})
			if out := c.does(workPlan, planOf(extra)); !strings.Contains(out, "Mostre o plano") {
				t.Fatal(out)
			}
			c.at(workOwner, "planejar")
			if p := (attemptPrompt(c)); !strings.Contains(p, "O PLANO ESPERA RESPOSTA") {
				t.Fatal(p)
			}
			// The engine cannot approve its own plan, skip it or use a reminder.
			approved := planOf(Event{"aprovado": true})
			c.refuses(workPlan, approved, "Ninguém respondeu")
			c.refuses(workPhase, step("pular", "planejar", "pressa"), "não pode ser pulado")
			c.job = 2
			c.e["_reminder"] = Event{"note": "x"}
			c.refuses(workPlan, approved, "Ninguém respondeu")
			delete(c.e, "_reminder")
			c.does(workPlan, approved)
			c.at(workRunning, "implementar")
			if w := c.now(); w.planState != planApproved {
				t.Fatal(w.planState)
			}
		})
	}
}

func attemptPrompt(c *deskCase) string {
	a := &attempt{r: Runtime{Root: c.root, DB: c.db}, j: Job{ID: c.job, Motor: "claude", Conversation: eventConversation(c.e)}, e: c.e, works: c.desk()}
	return a.workPrompt()
}

// Plans shown only out of caution stop being shown once the owner keeps
// approving them as they are. A real reason still asks.
func TestPlanHabit(t *testing.T) {
	c := deskFixture(t)
	caution := Event{"incerteza": "parece grande"}
	round := func(change bool) (asked bool) {
		c.does(workOpen, Event{"especialista": "operador", "titulo": "Migrar"})
		asked = strings.Contains(c.does(workPlan, planOf(caution)), "Mostre o plano")
		c.job++
		if asked {
			in := planOf(Event{"aprovado": true})
			if change {
				in["passos"] = []any{"outro caminho"}
			}
			c.does(workPlan, in)
			if w := c.now(); (w.planState == planChanged) != change {
				t.Fatal(w.planState)
			}
		}
		c.does(workPhase, step("encerrar", "", "fim"))
		return asked
	}
	for i := range 5 {
		if !round(i == 0) {
			t.Fatal("learned too early", i)
		}
	}
	if round(false) {
		t.Fatal("did not learn")
	}
	c.does(workOpen, Event{"especialista": "operador", "titulo": "Migrar"})
	if out := c.does(workPlan, planOf(Event{"sem_volta": []any{"apaga o banco"}})); !strings.Contains(out, "Mostre o plano") {
		t.Fatal(out)
	}
}

func TestLinkedWorks(t *testing.T) {
	c := deskFixture(t)
	c.does(workOpen, Event{"especialista": "investigador", "titulo": "Achar o 403"})
	c.refuses(workOpen, Event{"especialista": "investigador", "titulo": "Achar o 403"}, "já foi aberto")
	if out := c.does(workOpen, Event{"especialista": "desenvolvedor", "titulo": "Corrigir o 403"}); !strings.Contains(out, "Ligado ao #1") {
		t.Fatal(out)
	}
	if out := c.does(workPhase, step("encerrar", "", "não precisa mais")); !strings.Contains(out, "De volta ao #1, investigador") {
		t.Fatal(out)
	}
	c.at(workRunning, "delimitar")
	// Correcting the choice restarts the phases of the same work.
	c.does(workOpen, Event{"especialista": "arquiteto", "titulo": "Desenhar a borda", "trocar": true})
	if w := c.now(); w.id != 1 || w.name != "arquiteto" || w.title != "Desenhar a borda" {
		t.Fatal(w)
	}
	// Another person in the thread has their own work.
	c.e = Event{"kind": "request", "user": "UOUTRA", "channel": c.e.Str("channel"), "ts": "9", "thread_ts": eventThread(c.e)}
	if c.now() != nil {
		t.Fatal("shared work")
	}
}

func TestOwnerDecides(t *testing.T) {
	c := deskFixture(t)
	c.does(workOpen, Event{"especialista": "arquiteto", "titulo": "Escolher a fila"})
	for _, name := range []string{"problema", "atual", "opcoes", "recomendar"} {
		c.does(workPhase, step("concluir", name, "feito, com links"))
	}
	c.refuses(workPhase, step("concluir", "decidir", "escolheu a 1"), "resposta de quem pediu")
	c.job = 2
	c.does(workPhase, step("concluir", "decidir", "escolheu a 1"))
	c.at(workRunning, "dividir")
}

func TestReadingSpecialist(t *testing.T) {
	c := deskFixture(t)
	edit := func(path string) Event {
		return Event{"tool_name": "Edit", "input": Event{"file_path": path}}
	}
	k := c.desk()
	if k.refuse(claudeTool, edit("/repo/a.go")) != "" {
		t.Fatal("no work, no rule")
	}
	c.does(workOpen, Event{"especialista": "investigador", "titulo": "Achar o 403"})
	if why := k.refuse(claudeTool, edit("/repo/a.go")); !strings.Contains(why, "só lê") {
		t.Fatal(why)
	}
	if k.refuse(claudeTool, edit("/tmp/../repo/a.go")) == "" {
		t.Fatal("left the temporary folder")
	}
	if k.refuse(claudeTool, edit("/tmp/x/a.go")) != "" {
		t.Fatal("temporary file")
	}
	// A later request that never touched the work is not bound by it.
	c.job = 2
	if c.desk().refuse(claudeTool, edit("/repo/a.go")) != "" {
		t.Fatal("unrelated request")
	}
	c.job = 1
	c.does(workOpen, Event{"especialista": "desenvolvedor", "titulo": "Corrigir o 403"})
	if k.refuse(claudeTool, edit("/repo/a.go")) != "" {
		t.Fatal("developer")
	}
}

func TestSpecialistAccess(t *testing.T) {
	c := deskFixture(t)
	k := c.desk()
	k.access = capRead
	for _, name := range []string{"desenvolvedor", "operador"} {
		if _, err := k.handle(context.Background(), workOpen, Event{"especialista": name, "titulo": "x"}); err == nil || strings.Contains(err.Error(), "operador") {
			t.Fatal(name, err)
		}
	}
	p := specialistPrompt(func() []specialist { l, _ := specialists(c.root); return l }(), capRead, nil, false)
	if strings.Contains(p, "desenvolvedor:") || !strings.Contains(p, "investigador:") {
		t.Fatal(p)
	}
	m := messenger{db: c.db, works: k, onlyWork: true}
	for _, tool := range []string{messageSend, messageFind, messageDelete, reminderSet, reminderList} {
		if _, err := m.handle(context.Background(), 1, Event{"tool": tool, "input": Event{}}); err == nil || !strings.Contains(err.Error(), "indisponível") {
			t.Fatal(tool, err)
		}
	}
}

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
	c.refuses(workOpen, Event{"especialista": "desenvolvedor", "titulo": "Subir"}, "escolheu o especialista operador")
	c.does(workOpen, Event{"especialista": "operador", "titulo": "Subir"})
	if out := say("revisor"); !strings.Contains(out, "próximo pedido") || c.now().name != "revisor" {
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
		"falha":    {fail: providerFailure("engine_closed"), want: "primeira"},
	} {
		t.Run(name, func(t *testing.T) {
			c := deskFixture(t)
			if _, err := c.db.Exec("UPDATE jobs SET status='running',motor='claude'"); err != nil {
				t.Fatal(err)
			}
			calls := 0
			r := Runtime{Root: c.root, DB: c.db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
			r.Execute = func(_ context.Context, req ProviderRequest) (string, string, map[string]int, error) {
				calls++
				if calls == 1 {
					if !strings.Contains(req.Prompt, "Especialistas:") || !strings.Contains(req.Agents, reviewAgent) {
						t.Error("prompt")
					}
					c.does(workOpen, Event{"especialista": "operador", "titulo": "Subir"})
					return "s1", "primeira", map[string]int{"output_tokens": 2}, nil
				}
				if req.Session != "s1" || !strings.Contains(req.Prompt, "AVISO DO CONTROLADOR") {
					t.Error("second turn", req.Session)
				}
				if tc.wait {
					c.does(workPhase, step("esperar_outro", "", "janela às 20h"))
				}
				return "s1", tc.second, map[string]int{"output_tokens": 3}, tc.fail
			}
			out, err := r.perform(context.Background(), Job{ID: 1, Motor: "claude", Conversation: eventConversation(c.e), Events: []Event{c.e}})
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
	c.does(workOpen, Event{"especialista": "operador", "titulo": "Subir"})
	e := Event{"kind": "request", "user": owner, "channel": botDM, "text": "que horas são?", "ts": "2", "thread_ts": eventThread(c.e)}
	if _, err := c.db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(2,'k2',?,'request',?,'running','claude',1,1)", base.JSON(e), eventConversation(e)); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r := Runtime{Root: c.root, DB: c.db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	r.Execute = func(_ context.Context, req ProviderRequest) (string, string, map[string]int, error) {
		calls++
		if !strings.Contains(req.Prompt, "TRABALHO ABERTO NESTA THREAD") {
			t.Error("prompt")
		}
		return "s1", "dez e meia", nil, nil
	}
	if out, err := r.perform(context.Background(), Job{ID: 2, Motor: "claude", Conversation: eventConversation(e), Events: []Event{e}}); err != nil || calls != 1 || out != "dez e meia" {
		t.Fatal(calls, out, err)
	}
}

func TestWorkCard(t *testing.T) {
	c := deskFixture(t)
	c.does(workOpen, Event{"especialista": "operador", "titulo": "Subir a loja"})
	c.does(workPlan, planOf(nil))
	if _, err := c.db.Exec("INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,first_seen,updated) VALUES(1,1,'a','tool_use','Bash','running',1,1)"); err != nil {
		t.Fatal(err)
	}
	plan, _ := (Runtime{DB: c.db, Root: c.root}).agentCard(1, 1, 1, eventConversation(c.e), "Executando IA")
	tasks := base.Items(plan["tasks"])
	if !strings.HasPrefix(plan.Str("title"), "Operador · Subir a loja") || len(tasks) != 4 || tasks[0].Str("status") != "complete" || tasks[1].Str("status") != "in_progress" || tasks[2].Str("status") != "pending" {
		t.Fatal(plan)
	}
}

func TestSpecialistModels(t *testing.T) {
	agents := base.Parse(specialistAgents("opus", ""))
	if base.Map(agents[reviewAgent]).Str("model") != "opus" || agents[plannerAgent] != nil {
		t.Fatal(agents)
	}
	agents = base.Parse(specialistAgents("sonnet", "opus"))
	if base.Map(agents[reviewAgent]).Str("model") != "opus" || base.Map(agents[plannerAgent]).Str("model") != "opus" {
		t.Fatal(agents)
	}
	args := strings.Join(providerArgs(ProviderRequest{Motor: "claude", Agents: "{}", Approve: func(string, Event) bool { return false }}), " ")
	if !strings.Contains(args, "--agents {}") || strings.Contains(strings.Join(providerArgs(ProviderRequest{Motor: "claude", Agents: "{}", ReadOnly: true}), " "), "--agents") {
		t.Fatal(args)
	}
	for slot, want := range map[string]string{subagents: "dos subagentes", planners: "do planejamento"} {
		for _, motor := range []string{"claude", "codex"} {
			if who, _ := helperWords(motor + slot); who != want || modelEngine(motor+slot) != motor {
				t.Fatal(motor, slot)
			}
		}
	}
}
