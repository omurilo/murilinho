package works

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

type deskCase struct {
	*testing.T
	db   *sql.DB
	root string
	job  int64
	pr   Pull
	who  string
	old  bool // the request is a reminder
}

func deskFixture(t *testing.T) *deskCase {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	return &deskCase{T: t, db: db, root: root, job: 1, who: "UANA"}
}

func (c *deskCase) desk() *Desk {
	return &Desk{DB: c.db, Root: c.root, Job: c.job, Conversation: "D1:1", Requester: c.who, Reminder: c.old, ReadPull: func(context.Context, string) Pull { return c.pr }}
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
func (c *deskCase) now() *Work { return c.desk().Current() }
func (c *deskCase) at(status, Phase string) {
	c.Helper()
	w := c.now()
	if w == nil || w.Status != status || w.Active() == nil || w.Active().Name != Phase {
		c.Fatalf("esperava %s em %s: %s", status, Phase, base.JSON(w.summary()))
	}
}
func step(action, Phase, text string) Event {
	return Event{"acao": action, "fase": Phase, "texto": text}
}
func planOf(extra Event) Event {
	out := Event{"resumo": "corrigir o filtro", "passos": []any{"mudar filtro.go", "rodar os testes"}}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

const pullURL = "https://github.com/acme/loja/pull/7"

func TestBuiltinSpecialists(t *testing.T) {
	list, problems := Catalog(t.TempDir())
	if len(problems) != 0 || len(list) != 5 {
		t.Fatal(list, problems)
	}
	for _, s := range list {
		if s.guide == "" || s.When == "" || len(s.Phases) < 4 {
			t.Fatal(s.Name)
		}
	}
	// Only the owner operates, and only who may build gets a developer.
	for access, want := range map[string]string{"": "desenvolvedor investigador revisor arquiteto operador", Build: "desenvolvedor investigador revisor arquiteto", Read: "investigador revisor arquiteto"} {
		var got []string
		for _, s := range list {
			if s.allows(access) {
				got = append(got, s.Name)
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
	list, problems := Catalog(root)
	if len(list) != 6 || len(problems) != 2 {
		t.Fatal(len(list), problems)
	}
	own, _ := Find(root, "revisor")
	added, _ := Find(root, "dados")
	// Silence about access means reading, for the owner alone.
	if own.When != "revisar do nosso jeito" || !own.Reads || own.Delegated != "" || own.guide != "Use a regra da casa." || added.Reads || !added.allows(Read) {
		t.Fatal(own, added)
	}
}

func TestDeveloperWork(t *testing.T) {
	c := deskFixture(t)
	c.refuses(ToolPhase, step("concluir", "planejar", "x"), "Não há trabalho aberto")
	if out := c.does(ToolOpen, Event{"especialista": "desenvolvedor", "titulo": "Corrigir o filtro"}); !strings.Contains(out, "Fase atual: planejar") || !strings.Contains(out, "subagentes") {
		t.Fatal(out)
	}
	c.at(Running, "planejar")
	c.refuses(ToolPhase, step("concluir", "planejar", "pensei"), ToolPlan)
	if out := c.does(ToolPlan, planOf(nil)); !strings.Contains(out, "Siga direto") {
		t.Fatal(out)
	}
	c.at(Running, "implementar")
	c.refuses(ToolPhase, step("concluir", "validar", "x"), "A fase atual é implementar")
	c.refuses(ToolPhase, step("concluir", "implementar", "usei "+"ghp_"+strings.Repeat("a1", 15)), "credencial")
	long := "mudei /tmp/projetos/uma-pasta-bem-comprida/servico/interno/aplicacao/filtro/regras.go, senha=abc123" // ggignore
	c.does(ToolPhase, step("andamento", "implementar", long))
	if got := c.now().Active().Evidence; !strings.Contains(got, "/filtro/regras.go") || strings.Contains(got, "abc123") {
		t.Fatal(got)
	}
	c.does(ToolPhase, step("concluir", "implementar", "commit 1a2b3c"))
	c.does(ToolPhase, step("concluir", "validar", "12 testes"))

	// The reviewer has to run in this phase, after this round of changes.
	c.refuses(ToolPhase, step("concluir", "revisar", "sem achados"), "não rodou")
	c.desk().Refuse(Event{"tool_name": "Agent", "input": Event{"subagent_type": Reviewer}})
	c.does(ToolPhase, step("voltar", "implementar", "a revisão achou um vazamento"))
	c.at(Running, "implementar")
	if p := c.now().Active(); p.Rounds != 1 || p.Evidence != "" {
		t.Fatal(p)
	}
	time.Sleep(2 * time.Millisecond)
	c.does(ToolPhase, step("concluir", "implementar", "commit 4d5e6f"))
	c.does(ToolPhase, step("concluir", "validar", "13 testes"))
	c.refuses(ToolPhase, step("concluir", "revisar", "sem achados"), "não rodou")
	c.desk().Refuse(Event{"tool_name": "Agent", "input": Event{"subagent_type": Reviewer}})
	c.does(ToolPhase, step("concluir", "revisar", "sem achados"))

	c.refuses(ToolPhase, step("concluir", "pr", "abri a PR"), "link")
	c.pr = Pull{State: "OPEN", Failed: true}
	c.refuses(ToolPhase, step("concluir", "pr", pullURL), "CI da PR falhou")
	c.pr = Pull{State: "OPEN", Running: true}
	c.refuses(ToolPhase, step("concluir", "pr", pullURL), "ainda está rodando")
	c.pr = Pull{State: "OPEN"}
	c.does(ToolPhase, step("concluir", "pr", pullURL))
	c.refuses(ToolPhase, step("concluir", "entregar", pullURL), "ainda não foi mergeada")
	c.pr = Pull{}
	c.refuses(ToolPhase, step("concluir", "entregar", pullURL), "Não consegui conferir")
	c.does(ToolPhase, step("esperar_dono", "entregar", "ok para mergear "+pullURL))
	c.at(WaitsOwner, "entregar")
	c.pr = Pull{State: "MERGED"}
	if out := c.does(ToolPhase, step("concluir", "entregar", pullURL)); !strings.Contains(out, "terminado") {
		t.Fatal(out)
	}
	if c.now() != nil {
		t.Fatal("still open")
	}
	w, err := ByID(c.db, 1)
	if err != nil || w.Status != Done {
		t.Fatal(w, err)
	}
	// What was read by the controller is told apart from what was declared.
	for _, p := range w.Phases {
		if want := base.In(p.Name, "planejar", "revisar", "pr", "entregar"); p.State != "done" || p.Checked != want {
			t.Fatal(p)
		}
	}
}

// Without an answer from the source the PR phase closes as declared.
func TestPullUnavailable(t *testing.T) {
	c := deskFixture(t)
	if ok, err := c.desk().verify(context.Background(), Phase{Proof: proofPR}, pullURL); ok || err != nil {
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
			c.does(ToolOpen, Event{"especialista": "desenvolvedor", "titulo": "Trocar o login"})
			if out := c.does(ToolPlan, planOf(extra)); !strings.Contains(out, "Mostre o plano") {
				t.Fatal(out)
			}
			c.at(WaitsOwner, "planejar")
			if p := Prompt(nil, "", c.now(), false); !strings.Contains(p, "O PLANO ESPERA RESPOSTA") {
				t.Fatal(p)
			}
			// The engine cannot approve its own plan, skip it or use a reminder.
			approved := planOf(Event{"aprovado": true})
			c.refuses(ToolPlan, approved, "Ninguém respondeu")
			c.refuses(ToolPhase, step("pular", "planejar", "pressa"), "não pode ser pulado")
			c.job = 2
			c.old = true
			c.refuses(ToolPlan, approved, "Ninguém respondeu")
			c.old = false
			c.does(ToolPlan, approved)
			c.at(Running, "implementar")
			if w := c.now(); w.PlanState != planApproved {
				t.Fatal(w.PlanState)
			}
		})
	}
}

// Plans shown only out of caution stop being shown once the owner keeps
// approving them as they are. A real reason still asks.
func TestPlanHabit(t *testing.T) {
	c := deskFixture(t)
	caution := Event{"incerteza": "parece grande"}
	round := func(change bool) (asked bool) {
		c.does(ToolOpen, Event{"especialista": "operador", "titulo": "Migrar"})
		asked = strings.Contains(c.does(ToolPlan, planOf(caution)), "Mostre o plano")
		c.job++
		if asked {
			in := planOf(Event{"aprovado": true})
			if change {
				in["passos"] = []any{"outro caminho"}
			}
			c.does(ToolPlan, in)
			if w := c.now(); (w.PlanState == planChanged) != change {
				t.Fatal(w.PlanState)
			}
		}
		c.does(ToolPhase, step("encerrar", "", "fim"))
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
	c.does(ToolOpen, Event{"especialista": "operador", "titulo": "Migrar"})
	if out := c.does(ToolPlan, planOf(Event{"sem_volta": []any{"apaga o banco"}})); !strings.Contains(out, "Mostre o plano") {
		t.Fatal(out)
	}
}

func TestLinkedWorks(t *testing.T) {
	c := deskFixture(t)
	c.does(ToolOpen, Event{"especialista": "investigador", "titulo": "Achar o 403"})
	c.refuses(ToolOpen, Event{"especialista": "investigador", "titulo": "Achar o 403"}, "já foi aberto")
	if out := c.does(ToolOpen, Event{"especialista": "desenvolvedor", "titulo": "Corrigir o 403"}); !strings.Contains(out, "Ligado ao #1") {
		t.Fatal(out)
	}
	if out := c.does(ToolPhase, step("encerrar", "", "não precisa mais")); !strings.Contains(out, "De volta ao #1, investigador") {
		t.Fatal(out)
	}
	c.at(Running, "delimitar")
	// Correcting the choice restarts the phases of the same work.
	c.does(ToolOpen, Event{"especialista": "arquiteto", "titulo": "Desenhar a borda", "trocar": true})
	if w := c.now(); w.ID != 1 || w.Name != "arquiteto" || w.Title != "Desenhar a borda" {
		t.Fatal(w)
	}
	// Another person in the thread has their own work.
	c.who = "UOUTRA"
	if c.now() != nil {
		t.Fatal("shared work")
	}
}

func TestOwnerDecides(t *testing.T) {
	c := deskFixture(t)
	c.does(ToolOpen, Event{"especialista": "arquiteto", "titulo": "Escolher a fila"})
	for _, name := range []string{"problema", "atual", "opcoes", "recomendar"} {
		c.does(ToolPhase, step("concluir", name, "feito, com links"))
	}
	c.refuses(ToolPhase, step("concluir", "decidir", "escolheu a 1"), "resposta de quem pediu")
	c.job = 2
	c.does(ToolPhase, step("concluir", "decidir", "escolheu a 1"))
	c.at(Running, "dividir")
}

func TestReadingSpecialist(t *testing.T) {
	c := deskFixture(t)
	edit := func(path string) Event {
		return Event{"tool_name": "Edit", "input": Event{"file_path": path}}
	}
	k := c.desk()
	if k.Refuse(edit("/repo/a.go")) != "" {
		t.Fatal("no work, no rule")
	}
	c.does(ToolOpen, Event{"especialista": "investigador", "titulo": "Achar o 403"})
	if why := k.Refuse(edit("/repo/a.go")); !strings.Contains(why, "só lê") {
		t.Fatal(why)
	}
	if k.Refuse(edit("/tmp/../repo/a.go")) == "" {
		t.Fatal("left the temporary folder")
	}
	if k.Refuse(edit("/tmp/x/a.go")) != "" {
		t.Fatal("temporary file")
	}
	// A later request that never touched the work is not bound by it.
	c.job = 2
	if c.desk().Refuse(edit("/repo/a.go")) != "" {
		t.Fatal("unrelated request")
	}
	c.job = 1
	c.does(ToolOpen, Event{"especialista": "desenvolvedor", "titulo": "Corrigir o 403"})
	if k.Refuse(edit("/repo/a.go")) != "" {
		t.Fatal("developer")
	}
}

func TestSpecialistAccess(t *testing.T) {
	c := deskFixture(t)
	k := c.desk()
	k.Access = Read
	for _, name := range []string{"desenvolvedor", "operador"} {
		if _, err := k.Handle(context.Background(), ToolOpen, Event{"especialista": name, "titulo": "x"}); err == nil || strings.Contains(err.Error(), "operador") {
			t.Fatal(name, err)
		}
	}
	p := Prompt(func() []Specialist { l, _ := Catalog(c.root); return l }(), Read, nil, false)
	if strings.Contains(p, "desenvolvedor:") || !strings.Contains(p, "investigador:") {
		t.Fatal(p)
	}
}

func TestSpecialistModels(t *testing.T) {
	agents := base.Parse(Agents("opus", ""))
	if base.Map(agents[Reviewer]).Str("model") != "opus" || agents[Planner] != nil {
		t.Fatal(agents)
	}
	agents = base.Parse(Agents("sonnet", "opus"))
	if base.Map(agents[Reviewer]).Str("model") != "opus" || base.Map(agents[Planner]).Str("model") != "opus" {
		t.Fatal(agents)
	}
}
