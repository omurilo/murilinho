package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"murilinho/internal/base"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// A work is what the owner asked for as a whole. It spans the requests of a
// thread, while a job is one message. The engine leads it through these tools,
// and the controller keeps the state and checks what can be checked.
const (
	workOpen  = "trabalho_abrir"
	workPlan  = "trabalho_plano"
	workPhase = "trabalho_fase"

	workRunning = "running"
	workOwner   = "owner" // waits for who asked
	workOther   = "other" // waits for someone else or for an hour
	workDone    = "done"
	workStopped = "stopped"

	planGuide    = "guide" // recorded and followed, nobody was asked
	planAsked    = "asked"
	planApproved = "approved"
	planChanged  = "changed" // approved with changes

	workDepth = 6 // open works, one inside the other
)

type phase struct {
	pos                      int
	name, title, exit, proof string
	state, evidence          string // pending, active, done, skipped
	checked                  bool
	job                      int64
	started, finished        float64
	rounds                   int
}

type work struct {
	id, parent, job, touched int64
	name, title, status      string
	requester, conversation  string
	planState, note          string
	plan                     Event
	phases                   []phase
	spec                     specialist
	created, updated         float64
}

func (w *work) active() *phase {
	for i := range w.phases {
		if w.phases[i].state == "active" {
			return &w.phases[i]
		}
	}
	return nil
}

func (w *work) plans() bool {
	for _, p := range w.phases {
		if p.proof == proofPlan {
			return true
		}
	}
	return false
}

func (w *work) state() Event {
	var phases []Event
	for _, p := range w.phases {
		e := Event{"fase": p.name, "estado": map[string]string{"pending": "pendente", "active": "atual", "done": "concluída", "skipped": "pulada"}[p.state]}
		if p.evidence != "" {
			e["registro"] = p.evidence
		}
		phases = append(phases, e)
	}
	out := Event{"numero": w.id, "especialista": w.name, "titulo": w.title, "situacao": map[string]string{workRunning: "andando", workOwner: "esperando quem pediu", workOther: "esperando outra pessoa"}[w.status], "fases": phases}
	if w.note != "" {
		out["espera"] = w.note
	}
	if len(w.plan) > 0 {
		out["plano"] = w.plan
	}
	return out
}

type rowsQuery interface {
	store.Query
	Query(string, ...any) (*sql.Rows, error)
}

const workColumns = "SELECT id,parent,job_id,touched,specialist,title,status,requester,conversation,plan_state,note,plan,created,updated FROM works "

// readWork loads one work with its phases. sql.ErrNoRows means there is none.
func readWork(q rowsQuery, where string, args ...any) (*work, error) {
	w := &work{}
	var plan string
	err := q.QueryRow(workColumns+where, args...).Scan(&w.id, &w.parent, &w.job, &w.touched, &w.name, &w.title, &w.status, &w.requester, &w.conversation, &w.planState, &w.note, &plan, &w.created, &w.updated)
	if err != nil {
		return nil, err
	}
	w.plan = base.Parse(plan)
	rows, err := q.Query("SELECT pos,name,title,exit,proof,state,evidence,checked,job_id,started,finished,rounds FROM work_phases WHERE work_id=? ORDER BY pos", w.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p phase
		if err = rows.Scan(&p.pos, &p.name, &p.title, &p.exit, &p.proof, &p.state, &p.evidence, &p.checked, &p.job, &p.started, &p.finished, &p.rounds); err != nil {
			return nil, err
		}
		w.phases = append(w.phases, p)
	}
	return w, rows.Err()
}

// currentWork is the innermost open work of a person in a thread. Two people
// in one thread never move each other's work.
func currentWork(q rowsQuery, conversation, requester string) (*work, error) {
	w, err := readWork(q, "WHERE conversation=? AND requester=? AND status NOT IN ('done','stopped') ORDER BY id DESC LIMIT 1", conversation, requester)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return w, err
}

func workEvent(tx *sql.Tx, work, job int64, kind, text string) error {
	_, err := tx.Exec("INSERT INTO work_events(work_id,job_id,at,kind,text) VALUES(?,?,?,?,?)", work, job, store.Now(), kind, workCut(text, 1000))
	return err
}

func startPhases(tx *sql.Tx, id, job int64, s specialist) error {
	if _, err := tx.Exec("DELETE FROM work_phases WHERE work_id=?", id); err != nil {
		return err
	}
	now := store.Now()
	for i, p := range s.phases {
		state, started := "pending", 0.0
		if i == 0 {
			state, started = "active", now
		}
		if _, err := tx.Exec("INSERT INTO work_phases(work_id,pos,name,title,exit,proof,state,evidence,checked,job_id,started,finished,rounds) VALUES(?,?,?,?,?,?,?,'',0,?,?,0,0)", id, i+1, p.name, p.title, p.exit, p.proof, state, job, started); err != nil {
			return err
		}
	}
	return nil
}

func createWork(tx *sql.Tx, conversation, requester string, job, parent int64, title string, s specialist) (int64, error) {
	now := store.Now()
	res, err := tx.Exec("INSERT INTO works(conversation,requester,specialist,title,parent,status,plan,plan_state,note,job_id,touched,created,updated) VALUES(?,?,?,?,?,?,'{}','','',?,?,?,?)", conversation, requester, s.name, title, parent, workRunning, job, job, now, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err == nil {
		err = startPhases(tx, id, job, s)
	}
	if err == nil {
		err = workEvent(tx, id, job, "open", s.name+": "+title)
	}
	return id, err
}

// switchWork changes the way of working and starts its phases over. What was
// done stays in the history.
func switchWork(tx *sql.Tx, w *work, job int64, s specialist) error {
	if _, err := tx.Exec("UPDATE works SET specialist=?,status=?,plan='{}',plan_state='',note='',touched=?,updated=? WHERE id=?", s.name, workRunning, job, store.Now(), w.id); err != nil {
		return err
	}
	if err := startPhases(tx, w.id, job, s); err != nil {
		return err
	}
	return workEvent(tx, w.id, job, "switch", w.name+" → "+s.name)
}

// workDesk answers the work tools of one execution.
type workDesk struct {
	db     *sql.DB
	root   string
	motor  string
	job    int64
	origin Event
	access string // "" for the owner, else the access of who asked
	readPR func(context.Context, string) Event
}

func workTool(name string) bool { return base.In(name, workOpen, workPlan, workPhase) }

func workTools(tool func(string, string, []string, Event) Event, field func(string) Event) []Event {
	list := func(text string) Event {
		return Event{"type": "array", "items": Event{"type": "string"}, "description": text}
	}
	yes := func(text string) Event { return Event{"type": "boolean", "description": text} }
	return []Event{
		tool(workOpen, "Abre um trabalho com fases, conduzido por um especialista, e devolve o roteiro dele. Use antes de começar algo com mais de uma etapa. Não use para pergunta, recado ou ajuste de uma etapa.", []string{"especialista", "titulo"}, Event{
			"especialista": field("Nome do especialista"),
			"titulo":       field("O que será entregue, curto e específico, até 65 caracteres, sem dados privados"),
			"trocar":       yes("Troca o especialista do trabalho aberto em vez de abrir outro, quando quem pediu corrigir a escolha. As fases recomeçam"),
		}),
		tool(workPlan, "Registra o plano do trabalho e fecha a fase de planejamento. A resposta diz se é para seguir direto ou mostrar o plano antes.", []string{"resumo", "passos"}, Event{
			"resumo":    field("O que muda e o que é considerado pronto, em até três frases"),
			"passos":    list("Passos em ordem, cada um com arquivos ou alvos e o que prova que deu certo"),
			"duvidas":   list("Só decisões de quem pediu que mudam o resultado e que não dá para descobrir. Vazio na maioria dos casos"),
			"sem_volta": list("Efeitos que não podem ser desfeitos ou param algo em uso, como apagar dados. Merge, deploy e apply comuns já têm aprovação própria e não entram"),
			"quer_ver":  yes("Quem pediu disse que quer ver ou aprovar o plano antes"),
			"incerteza": field("Opcional. Por que vale mostrar o plano mesmo sem dúvida nem efeito sem volta"),
			"aprovado":  yes("O plano tinha sido mostrado e a mensagem atual o aprova. Inclua os ajustes pedidos"),
		}),
		tool(workPhase, "Atualiza a fase atual do trabalho.", []string{"acao"}, Event{
			"acao":  Event{"type": "string", "enum": []string{"concluir", "andamento", "voltar", "pular", "esperar_dono", "esperar_outro", "encerrar"}, "description": "concluir fecha a fase atual com a prova; andamento registra um progresso parcial; voltar reabre uma fase anterior; pular exige motivo; esperar_dono e esperar_outro dizem de quem depende; encerrar termina o trabalho sem concluir"},
			"fase":  field("Nome da fase. Em voltar, a fase que reabre. Nas outras, a fase atual"),
			"texto": field("A prova, o progresso, o motivo ou o que se espera e de quem. Inclua links. Sem credenciais"),
		}),
	}
}

func (k workDesk) handle(ctx context.Context, tool string, in Event) (string, error) {
	switch tool {
	case workOpen:
		return k.open(in)
	case workPlan:
		return k.plan(in)
	case workPhase:
		return k.phase(ctx, in)
	}
	return "", errors.New("Ferramenta desconhecida.")
}

func (k workDesk) change(fn func(*sql.Tx, *work) error) error {
	return store.Tx(k.db, func(tx *sql.Tx) error {
		w, err := currentWork(tx, eventConversation(k.origin), k.origin.Str("user"))
		if err != nil {
			return errors.New("Não consegui ler o trabalho. Siga sem ele.")
		}
		return fn(tx, w)
	})
}

// workText refuses a credential and hides what looks like one. Long paths and
// links are ordinary here, so the strict filter of other texts does not serve.
func workText(v string, limit int) (string, error) {
	v = strings.TrimSpace(v)
	if credentialShape.MatchString(v) {
		return "", errors.New("O texto parece conter uma credencial. Nada foi registrado. Escreva de novo sem ela.")
	}
	if utf8.RuneCountInString(v) > limit {
		return "", fmt.Errorf("O texto passa de %d caracteres. Resuma.", limit)
	}
	v, _ = rules.MaskText(v)
	return v, nil
}

func workCut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (k workDesk) open(in Event) (string, error) {
	s, ok := findSpecialist(k.root, in.Str("especialista"))
	if !ok || !s.allows(k.access) {
		var names []string
		list, _ := specialists(k.root)
		for _, s := range list {
			if s.allows(k.access) {
				names = append(names, s.name)
			}
		}
		return "", errors.New("Especialista indisponível para este pedido. Opções: " + strings.Join(names, ", ") + ".")
	}
	title, err := workText(in.Str("titulo"), 120)
	if err != nil {
		return "", err
	}
	if title == "" {
		return "", errors.New("Dê um título ao trabalho.")
	}
	title = workCut(title, 65)
	out := ""
	err = k.change(func(tx *sql.Tx, w *work) error {
		var id, parent int64
		switch {
		case w != nil && in["trocar"] == true:
			if w.name == s.name {
				return errors.New("O trabalho aberto já é deste especialista.")
			}
			id = w.id
			if err := switchWork(tx, w, k.job, s); err != nil {
				return err
			}
		case w != nil && w.title == "":
			// The owner chose the specialist before saying what to do.
			if w.name != s.name {
				return errors.New("Quem pediu escolheu o especialista " + w.name + ". Abra com ele.")
			}
			id = w.id
		case w != nil && w.name == s.name && w.job == k.job:
			return fmt.Errorf("O trabalho #%d, deste especialista, já foi aberto neste pedido. Continue nele.", w.id)
		default:
			if w != nil {
				parent = w.id
				var depth int
				if err := tx.QueryRow("SELECT count(*) FROM works WHERE conversation=? AND requester=? AND status NOT IN ('done','stopped')", w.conversation, w.requester).Scan(&depth); err != nil {
					return err
				}
				if depth >= workDepth {
					return errors.New("Há trabalhos abertos demais nesta thread. Conclua ou encerre algum antes.")
				}
			}
			var err error
			if id, err = createWork(tx, eventConversation(k.origin), k.origin.Str("user"), k.job, parent, title, s); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("UPDATE works SET title=?,touched=?,updated=? WHERE id=?", title, k.job, store.Now(), id); err != nil {
			return err
		}
		out = fmt.Sprintf("Trabalho #%d aberto.", id)
		if parent != 0 {
			out += fmt.Sprintf(" Ligado ao #%d, que volta quando este terminar.", parent)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	plan := plannerModel(k.db, eventConversation(k.origin), k.motor)
	out += "\n" + s.playbook() + workRules
	if s.phases[0].proof == proofPlan || (&work{phases: phasesOf(s)}).plans() {
		out += planRules + plannerNote(planning(runModel(k.db, k.motor, k.model()), plan))
	}
	return out + "\nFase atual: " + s.phases[0].name + ".", nil
}

func (k workDesk) model() (model string) {
	_ = k.db.QueryRow("SELECT coalesce(model,'') FROM jobs WHERE id=?", k.job).Scan(&model)
	return model
}

func phasesOf(s specialist) (out []phase) {
	for _, p := range s.phases {
		out = append(out, phase{proof: p.proof})
	}
	return out
}

func planList(v any) ([]string, error) {
	var out []string
	raw, _ := v.([]any)
	for _, one := range raw {
		s, _ := one.(string)
		s, err := workText(s, 600)
		if err != nil {
			return nil, err
		}
		if s != "" && len(out) < 30 {
			out = append(out, s)
		}
	}
	return out, nil
}

// planHabit reports whether the plans shown only out of caution came back
// approved as they were. Then showing the next one just adds a wait.
func planHabit(tx *sql.Tx, requester string, now float64) (bool, error) {
	rows, err := tx.Query("SELECT e.kind FROM work_events e JOIN works w ON w.id=e.work_id WHERE w.requester=? AND e.kind IN ('caution_ok','caution_changed') AND e.at>? ORDER BY e.id DESC LIMIT 5", requester, now-30*86400)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	n, same := 0, 0
	for rows.Next() {
		var kind string
		if err = rows.Scan(&kind); err != nil {
			return false, err
		}
		n++
		if kind == "caution_ok" {
			same++
		}
	}
	return n == 5 && same >= 4, rows.Err()
}

// planReason says why the plan must be shown before it is followed, or "". The
// history of the owner gave the default: asked "shall I go on?", the answer is
// almost always yes.
func planReason(tx *sql.Tx, requester string, in, plan Event) (reason string, caution bool, err error) {
	switch {
	case in["quer_ver"] == true:
		return "quem pediu quer ver o plano antes", false, nil
	case len(base.Strings(plan["duvidas"])) > 0:
		return "há uma decisão que é de quem pediu", false, nil
	case len(base.Strings(plan["sem_volta"])) > 0:
		return "o plano tem um efeito que não pode ser desfeito", false, nil
	case strings.TrimSpace(in.Str("incerteza")) != "":
		habit, err := planHabit(tx, requester, store.Now())
		if err != nil || habit {
			return "", false, err
		}
		return in.Str("incerteza"), true, nil
	}
	return "", false, nil
}

// answered reports whether who asked wrote something after the given request.
// A reminder repeats old words, so it answers nothing.
func (k workDesk) answered(asked int64) bool { return k.job > asked && !k.origin.Has("_reminder") }

func (k workDesk) plan(in Event) (string, error) {
	summary, err := workText(in.Str("resumo"), 1200)
	if err != nil {
		return "", err
	}
	plan := Event{"resumo": summary}
	for _, key := range []string{"passos", "duvidas", "sem_volta"} {
		list, err := planList(in[key])
		if err != nil {
			return "", err
		}
		if len(list) > 0 {
			plan[key] = list
		}
	}
	if _, err = workText(in.Str("incerteza"), 400); err != nil {
		return "", err
	}
	if summary == "" || plan["passos"] == nil {
		return "", errors.New("O plano precisa de resumo e passos.")
	}
	out := ""
	err = k.change(func(tx *sql.Tx, w *work) error {
		if w == nil || !w.plans() {
			return errors.New("Não há trabalho aberto com fase de plano. Abra com " + workOpen + " se for o caso.")
		}
		now := store.Now()
		state, status, note := planGuide, workRunning, ""
		p := w.active()
		planning := p != nil && p.proof == proofPlan
		switch {
		case w.planState == planAsked:
			if in["aprovado"] != true {
				state, status, note = planAsked, workOwner, w.note
				out = "Plano atualizado. Ele ainda espera aprovação: mostre o que mudou e termine a resposta."
				break
			}
			var asked int64
			if err := tx.QueryRow("SELECT coalesce(max(job_id),0) FROM work_events WHERE work_id=? AND kind IN ('asked','caution')", w.id).Scan(&asked); err != nil {
				return err
			}
			if !k.answered(asked) {
				return errors.New("Ninguém respondeu ao plano ainda. Mostre o plano e termine a resposta para receber a aprovação.")
			}
			state = planApproved
			if base.JSON(w.plan["passos"]) != base.JSON(base.Parse(base.JSON(plan))["passos"]) {
				state = planChanged
			}
			var caution bool
			if err := tx.QueryRow("SELECT kind='caution' FROM work_events WHERE work_id=? AND kind IN ('asked','caution') ORDER BY id DESC LIMIT 1", w.id).Scan(&caution); err != nil {
				return err
			}
			if caution {
				kind := "caution_ok"
				if state == planChanged {
					kind = "caution_changed"
				}
				if err := workEvent(tx, w.id, k.job, kind, ""); err != nil {
					return err
				}
			}
			out = "Aprovação registrada. Execute o plano pelos subagentes."
		default:
			reason, caution, err := planReason(tx, w.requester, in, plan)
			if err != nil {
				return err
			}
			out = "Plano registrado. Siga direto para a execução, pelos subagentes, sem perguntar se pode."
			if reason != "" {
				state, status, note = planAsked, workOwner, "aprovar o plano: "+workCut(reason, 300)
				kind := "asked"
				if caution {
					kind = "caution"
				}
				if err := workEvent(tx, w.id, k.job, kind, reason); err != nil {
					return err
				}
				out = "Mostre o plano antes de executar, porque " + workCut(reason, 300) + ". Termine a resposta com o resumo, os passos e a pergunta exata. Não altere nada até a resposta."
			}
		}
		if _, err := tx.Exec("UPDATE works SET plan=?,plan_state=?,status=?,note=?,touched=?,updated=? WHERE id=?", base.JSON(plan), state, status, note, k.job, now, w.id); err != nil {
			return err
		}
		if err := workEvent(tx, w.id, k.job, "plan", state+": "+summary); err != nil {
			return err
		}
		if state == planAsked || !planning {
			return nil
		}
		next, err := advance(tx, w, p, k.job, "done", summary, true)
		out += next
		return err
	})
	return out, err
}

// advance closes the current phase and opens the next one.
func advance(tx *sql.Tx, w *work, p *phase, job int64, state, evidence string, checked bool) (string, error) {
	now := store.Now()
	if _, err := tx.Exec("UPDATE work_phases SET state=?,evidence=?,checked=?,job_id=?,finished=? WHERE work_id=? AND pos=?", state, workCut(evidence, 1000), checked, job, now, w.id, p.pos); err != nil {
		return "", err
	}
	if err := workEvent(tx, w.id, job, state, p.title+": "+evidence); err != nil {
		return "", err
	}
	for _, next := range w.phases {
		if next.pos <= p.pos || next.state != "pending" {
			continue
		}
		if _, err := tx.Exec("UPDATE work_phases SET state='active',job_id=?,started=? WHERE work_id=? AND pos=?", job, now, w.id, next.pos); err != nil {
			return "", err
		}
		_, err := tx.Exec("UPDATE works SET status=?,note='',touched=?,updated=? WHERE id=?", workRunning, job, now, w.id)
		return " Fase atual: " + next.name + ", que fecha com " + next.exit + ".", err
	}
	return closeWork(tx, w, job, workDone, "")
}

func closeWork(tx *sql.Tx, w *work, job int64, status, note string) (string, error) {
	now := store.Now()
	if _, err := tx.Exec("UPDATE works SET status=?,note=?,touched=?,updated=? WHERE id=?", status, note, job, now, w.id); err != nil {
		return "", err
	}
	if err := workEvent(tx, w.id, job, "close", status+" "+note); err != nil {
		return "", err
	}
	out := fmt.Sprintf(" Trabalho #%d terminado.", w.id)
	parent, err := currentWork(tx, w.conversation, w.requester)
	if err != nil || parent == nil {
		return out, err
	}
	if p := parent.active(); p != nil {
		out += fmt.Sprintf(" De volta ao #%d, %s, na fase %s.", parent.id, parent.name, p.name)
	}
	_, err = tx.Exec("UPDATE works SET touched=?,updated=? WHERE id=?", job, now, parent.id)
	return out, err
}

var pullLink = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[1-9][0-9]*`)

// verify checks a proof against its source. The error says why the phase
// cannot close. Not checked and no error means the word of the engine.
func (k workDesk) verify(ctx context.Context, p phase, text string) (bool, error) {
	link := pullLink.FindString(text)
	switch p.proof {
	case proofPR, proofMerge:
		if link == "" {
			return false, errors.New("Informe o link da PR.")
		}
		pr := k.readPR(ctx, link)
		state := pr.Str("state")
		ci, _ := prState(pr)
		switch {
		case state == "MERGED":
			return true, nil
		case p.proof == proofMerge && state == "":
			return false, errors.New("Não consegui conferir o merge agora. Tente de novo em instantes ou deixe a fase esperando.")
		case p.proof == proofMerge:
			return false, errors.New("A PR ainda não foi mergeada. Se o merge depende de quem pediu, use esperar_dono.")
		case state == "":
			return false, nil
		case state == "CLOSED":
			return false, errors.New("A PR está fechada sem merge.")
		case strings.HasPrefix(ci, "CI falhou"):
			return false, errors.New("O CI da PR falhou. Corrija antes de fechar a fase.")
		case strings.HasPrefix(ci, "CI em andamento"):
			return false, errors.New("O CI ainda está rodando. Espere terminar.")
		}
		return true, nil
	case proofReview:
		var ran bool
		if err := k.db.QueryRow("SELECT EXISTS(SELECT 1 FROM work_events e JOIN works w ON w.id=e.work_id WHERE w.conversation=? AND w.requester=? AND e.kind='review' AND e.at>=?)", eventConversation(k.origin), k.origin.Str("user"), p.started).Scan(&ran); err != nil || !ran {
			return false, errors.New("A revisão independente não rodou nesta fase. Chame o agente " + reviewAgent + " com o diff e o objetivo, sem a tua opinião.")
		}
		return true, nil
	case proofOwner:
		if !k.answered(p.job) {
			return false, errors.New("Esta fase fecha com a resposta de quem pediu. Apresente a escolha, use esperar_dono e termine a resposta.")
		}
		return true, nil
	}
	return false, nil
}

func (k workDesk) phase(ctx context.Context, in Event) (string, error) {
	action, name := in.Str("acao"), strings.ToLower(strings.TrimSpace(in.Str("fase")))
	text, err := workText(in.Str("texto"), 1500)
	if err != nil {
		return "", err
	}
	if text == "" {
		return "", errors.New("Diga a prova, o progresso ou o motivo em texto.")
	}
	w, err := currentWork(k.db, eventConversation(k.origin), k.origin.Str("user"))
	if err != nil || w == nil || w.active() == nil {
		return "", errors.New("Não há trabalho aberto nesta thread.")
	}
	p := *w.active()
	checked := false
	if action == "concluir" {
		if name != p.name {
			return "", errors.New("A fase atual é " + p.name + ". Feche uma de cada vez.")
		}
		if p.proof == proofPlan {
			return "", errors.New("Esta fase fecha com " + workPlan + ".")
		}
		// Reading the PR takes seconds, so it stays out of the transaction.
		if checked, err = k.verify(ctx, p, text); err != nil {
			return "", err
		}
	}
	out := ""
	err = k.change(func(tx *sql.Tx, now *work) error {
		if now == nil || now.id != w.id || now.active() == nil || now.active().pos != p.pos || now.active().rounds != p.rounds {
			return errors.New("O trabalho mudou enquanto a fase era conferida. Veja o estado e tente de novo.")
		}
		stamp := store.Now()
		switch action {
		case "concluir":
			next, err := advance(tx, now, &p, k.job, "done", text, checked)
			out = "Fase concluída." + next
			return err
		case "pular":
			if p.proof == proofPlan && now.planState == planAsked {
				return errors.New("O plano espera resposta e não pode ser pulado.")
			}
			next, err := advance(tx, now, &p, k.job, "skipped", text, false)
			out = "Fase pulada." + next
			return err
		case "andamento":
			if _, err := tx.Exec("UPDATE work_phases SET evidence=? WHERE work_id=? AND pos=?", text, now.id, p.pos); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE works SET touched=?,updated=? WHERE id=?", k.job, stamp, now.id); err != nil {
				return err
			}
			out = "Andamento registrado."
			return workEvent(tx, now.id, k.job, "progress", p.title+": "+text)
		case "voltar":
			back := 0
			for _, one := range now.phases {
				if one.name == name && one.pos < p.pos {
					back = one.pos
				}
			}
			if back == 0 {
				return errors.New("Informe uma fase anterior à atual.")
			}
			if _, err := tx.Exec("UPDATE work_phases SET state=CASE WHEN pos=?1 THEN 'active' ELSE 'pending' END,rounds=rounds+(pos=?1),checked=0,evidence='',finished=0,started=CASE WHEN pos=?1 THEN ?2 ELSE 0 END,job_id=?3 WHERE work_id=?4 AND pos>=?1", back, stamp, k.job, now.id); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE works SET status=?,note='',touched=?,updated=?,plan_state=CASE WHEN (SELECT proof FROM work_phases WHERE work_id=works.id AND pos=?)=? THEN '' ELSE plan_state END WHERE id=?", workRunning, k.job, stamp, back, proofPlan, now.id); err != nil {
				return err
			}
			out = "De volta à fase " + name + "."
			return workEvent(tx, now.id, k.job, "back", name+": "+text)
		case "esperar_dono", "esperar_outro":
			status := workOwner
			if action == "esperar_outro" {
				status = workOther
			}
			if _, err := tx.Exec("UPDATE works SET status=?,note=?,touched=?,updated=? WHERE id=?", status, workCut(text, 400), k.job, stamp, now.id); err != nil {
				return err
			}
			out = "Espera registrada. Termine a resposta dizendo o que falta e de quem."
			return workEvent(tx, now.id, k.job, "wait", text)
		case "encerrar":
			next, err := closeWork(tx, now, k.job, workStopped, workCut(text, 400))
			out = "Encerrado." + next
			return err
		}
		return errors.New("Ação desconhecida.")
	})
	return out, err
}

// workReview notes that the independent reviewer was called, which is what
// closes a review phase.
func workReview(db *sql.DB, job int64, e Event) {
	_ = store.Tx(db, func(tx *sql.Tx) error {
		w, err := currentWork(tx, eventConversation(e), e.Str("user"))
		if err != nil || w == nil {
			return err
		}
		return workEvent(tx, w.id, job, "review", "")
	})
}
