package works

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	ToolOpen  = "trabalho_abrir"
	ToolPlan  = "trabalho_plano"
	ToolPhase = "trabalho_fase"

	// ReminderTool is named in the instructions, but the program answers it.
	ReminderTool = "agendar_lembrete"
)

// Pull is what the controller read about a PR. An empty State means that it
// could not be read.
type Pull struct {
	State           string
	Failed, Running bool // the CI
}

// Desk answers the work tools of one execution.
type Desk struct {
	DB   *sql.DB
	Root string
	Job  int64
	// Conversation and Requester tell whose work it is.
	Conversation, Requester string
	// Reminder marks a request that repeats old words, which answers nothing.
	Reminder bool
	Access   string // "" for the owner, else the access of who asked
	ReadPull func(ctx context.Context, link string) Pull
	// Planner reports whether a stronger model makes the plan.
	Planner func() bool
}

// IsTool reports the name of one of these tools.
func IsTool(name string) bool { return base.In(name, ToolOpen, ToolPlan, ToolPhase) }

// Tools describes them to the engine, in the format of the tool server.
func Tools(tool func(string, string, []string, Event) Event, field func(string) Event) []Event {
	list := func(text string) Event {
		return Event{"type": "array", "items": Event{"type": "string"}, "description": text}
	}
	yes := func(text string) Event { return Event{"type": "boolean", "description": text} }
	return []Event{
		tool(ToolOpen, "Abre um trabalho com fases, conduzido por um especialista, e devolve o roteiro dele. Use antes de começar algo com mais de uma etapa. Não use para pergunta, recado ou ajuste de uma etapa.", []string{"especialista", "titulo"}, Event{
			"especialista": field("Nome do especialista"),
			"titulo":       field("O que será entregue, curto e específico, até 65 caracteres, sem dados privados"),
			"trocar":       yes("Troca o especialista do trabalho aberto em vez de abrir outro, quando quem pediu corrigir a escolha. As fases recomeçam"),
		}),
		tool(ToolPlan, "Registra o plano do trabalho e fecha a fase de planejamento. A resposta diz se é para seguir direto ou mostrar o plano antes.", []string{"resumo", "passos"}, Event{
			"resumo":    field("O que muda e o que é considerado pronto, em até três frases"),
			"passos":    list("Passos em ordem, cada um com arquivos ou alvos e o que prova que deu certo"),
			"duvidas":   list("Só decisões de quem pediu que mudam o resultado e que não dá para descobrir. Vazio na maioria dos casos"),
			"sem_volta": list("Efeitos que não podem ser desfeitos ou param algo em uso, como apagar dados. Merge, deploy e apply comuns já têm aprovação própria e não entram"),
			"quer_ver":  yes("Quem pediu disse que quer ver ou aprovar o plano antes"),
			"incerteza": field("Opcional. Por que vale mostrar o plano mesmo sem dúvida nem efeito sem volta"),
			"aprovado":  yes("O plano tinha sido mostrado e a mensagem atual o aprova. Inclua os ajustes pedidos"),
		}),
		tool(ToolPhase, "Atualiza a fase atual do trabalho.", []string{"acao"}, Event{
			"acao":  Event{"type": "string", "enum": []string{"concluir", "andamento", "voltar", "pular", "esperar_dono", "esperar_outro", "encerrar"}, "description": "concluir fecha a fase atual com a prova; andamento registra um progresso parcial; voltar reabre uma fase anterior; pular exige motivo; esperar_dono e esperar_outro dizem de quem depende; encerrar termina o trabalho sem concluir"},
			"fase":  field("Nome da fase. Em voltar, a fase que reabre. Nas outras, a fase atual"),
			"texto": field("A prova, o progresso, o motivo ou o que se espera e de quem. Inclua links. Sem credenciais"),
		}),
	}
}

// Handle runs one tool and returns what the engine reads.
func (k Desk) Handle(ctx context.Context, tool string, in Event) (string, error) {
	switch tool {
	case ToolOpen:
		return k.open(in)
	case ToolPlan:
		return k.record(in)
	case ToolPhase:
		return k.move(ctx, in)
	}
	return "", errors.New("Ferramenta desconhecida.")
}

func (k Desk) change(fn func(*sql.Tx, *Work) error) error {
	return store.Tx(k.DB, func(tx *sql.Tx) error {
		w, err := currentWork(tx, k.Conversation, k.Requester)
		if err != nil {
			return errors.New("Não consegui ler o trabalho. Siga sem ele.")
		}
		return fn(tx, w)
	})
}

func (k Desk) open(in Event) (string, error) {
	s, ok := Find(k.Root, in.Str("especialista"))
	if !ok || !s.allows(k.Access) {
		var names []string
		list, _ := Catalog(k.Root)
		for _, s := range list {
			if s.allows(k.Access) {
				names = append(names, s.Name)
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
	err = k.change(func(tx *sql.Tx, w *Work) error {
		var id, parent int64
		switch {
		case w != nil && in["trocar"] == true:
			if w.Name == s.Name {
				return errors.New("O trabalho aberto já é deste especialista.")
			}
			id = w.ID
			if err := switchWork(tx, w, k.Job, s); err != nil {
				return err
			}
		case w != nil && w.Title == "":
			// The owner chose the specialist before saying what to do.
			if w.Name != s.Name {
				return errors.New("Quem pediu escolheu o especialista " + w.Name + ". Abra com ele.")
			}
			id = w.ID
		case w != nil && w.Name == s.Name && w.Job == k.Job:
			return fmt.Errorf("O trabalho #%d, deste especialista, já foi aberto neste pedido. Continue nele.", w.ID)
		default:
			if w != nil {
				parent = w.ID
				var depth int
				if err := tx.QueryRow("SELECT count(*) FROM works WHERE conversation=? AND requester=? AND status NOT IN ('done','stopped')", w.Conversation, w.Requester).Scan(&depth); err != nil {
					return err
				}
				if depth >= workDepth {
					return errors.New("Há trabalhos abertos demais nesta thread. Conclua ou encerre algum antes.")
				}
			}
			var err error
			if id, err = Create(tx, k.Conversation, k.Requester, k.Job, parent, title, s); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("UPDATE works SET title=?,touched=?,updated=? WHERE id=?", title, k.Job, store.Now(), id); err != nil {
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
	out += "\n" + s.playbook() + workRules
	if s.Phases[0].Proof == proofPlan || (&Work{Phases: phasesOf(s)}).plans() {
		out += planRules + plannerNote(k.Planner != nil && k.Planner())
	}
	return out + "\nFase atual: " + s.Phases[0].Name + ".", nil
}

func phasesOf(s Specialist) (out []Phase) {
	for _, p := range s.Phases {
		out = append(out, Phase{Proof: p.Proof})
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
func (k Desk) answered(asked int64) bool { return k.Job > asked && !k.Reminder }

func (k Desk) record(in Event) (string, error) {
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
	err = k.change(func(tx *sql.Tx, w *Work) error {
		if w == nil || !w.plans() {
			return errors.New("Não há trabalho aberto com fase de plano. Abra com " + ToolOpen + " se for o caso.")
		}
		now := store.Now()
		state, status, note := planGuide, Running, ""
		p := w.Active()
		Planning := p != nil && p.Proof == proofPlan
		switch {
		case w.PlanState == planAsked:
			if in["aprovado"] != true {
				state, status, note = planAsked, WaitsOwner, w.Note
				out = "Plano atualizado. Ele ainda espera aprovação: mostre o que mudou e termine a resposta."
				break
			}
			var asked int64
			if err := tx.QueryRow("SELECT coalesce(max(job_id),0) FROM work_events WHERE work_id=? AND kind IN ('asked','caution')", w.ID).Scan(&asked); err != nil {
				return err
			}
			if !k.answered(asked) {
				return errors.New("Ninguém respondeu ao plano ainda. Mostre o plano e termine a resposta para receber a aprovação.")
			}
			state = planApproved
			if base.JSON(w.Plan["passos"]) != base.JSON(base.Parse(base.JSON(plan))["passos"]) {
				state = planChanged
			}
			var caution bool
			if err := tx.QueryRow("SELECT kind='caution' FROM work_events WHERE work_id=? AND kind IN ('asked','caution') ORDER BY id DESC LIMIT 1", w.ID).Scan(&caution); err != nil {
				return err
			}
			if caution {
				kind := "caution_ok"
				if state == planChanged {
					kind = "caution_changed"
				}
				if err := workEvent(tx, w.ID, k.Job, kind, ""); err != nil {
					return err
				}
			}
			out = "Aprovação registrada. Execute o plano pelos subagentes."
		default:
			reason, caution, err := planReason(tx, w.Requester, in, plan)
			if err != nil {
				return err
			}
			out = "Plano registrado. Siga direto para a execução, pelos subagentes, sem perguntar se pode."
			if reason != "" {
				state, status, note = planAsked, WaitsOwner, "aprovar o plano: "+workCut(reason, 300)
				kind := "asked"
				if caution {
					kind = "caution"
				}
				if err := workEvent(tx, w.ID, k.Job, kind, reason); err != nil {
					return err
				}
				out = "Mostre o plano antes de executar, porque " + workCut(reason, 300) + ". Termine a resposta com o resumo, os passos e a pergunta exata. Não altere nada até a resposta."
			}
		}
		if _, err := tx.Exec("UPDATE works SET plan=?,plan_state=?,status=?,note=?,touched=?,updated=? WHERE id=?", base.JSON(plan), state, status, note, k.Job, now, w.ID); err != nil {
			return err
		}
		if err := workEvent(tx, w.ID, k.Job, "plan", state+": "+summary); err != nil {
			return err
		}
		if state == planAsked || !Planning {
			return nil
		}
		next, err := advance(tx, w, p, k.Job, "done", summary, true)
		out += next
		return err
	})
	return out, err
}

var pullLink = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[1-9][0-9]*`)

// verify checks a proof against its source. The error says why the phase
// cannot close. Not checked and no error means the word of the engine.
func (k Desk) verify(ctx context.Context, p Phase, text string) (bool, error) {
	link := pullLink.FindString(text)
	switch p.Proof {
	case proofPR, proofMerge:
		if link == "" {
			return false, errors.New("Informe o link da PR.")
		}
		pr := k.ReadPull(ctx, link)
		state := pr.State
		switch {
		case state == "MERGED":
			return true, nil
		case p.Proof == proofMerge && state == "":
			return false, errors.New("Não consegui conferir o merge agora. Tente de novo em instantes ou deixe a fase esperando.")
		case p.Proof == proofMerge:
			return false, errors.New("A PR ainda não foi mergeada. Se o merge depende de quem pediu, use esperar_dono.")
		case state == "":
			return false, nil
		case state == "CLOSED":
			return false, errors.New("A PR está fechada sem merge.")
		case pr.Failed:
			return false, errors.New("O CI da PR falhou. Corrija antes de fechar a fase.")
		case pr.Running:
			return false, errors.New("O CI ainda está rodando. Espere terminar.")
		}
		return true, nil
	case proofReview:
		var ran bool
		if err := k.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM work_events e JOIN works w ON w.id=e.work_id WHERE w.conversation=? AND w.requester=? AND e.kind='review' AND e.at>=?)", k.Conversation, k.Requester, p.Started).Scan(&ran); err != nil || !ran {
			return false, errors.New("A revisão independente não rodou nesta fase. Chame o agente " + Reviewer + " com o diff e o objetivo, sem a tua opinião.")
		}
		return true, nil
	case proofOwner:
		if !k.answered(p.Job) {
			return false, errors.New("Esta fase fecha com a resposta de quem pediu. Apresente a escolha, use esperar_dono e termine a resposta.")
		}
		return true, nil
	}
	return false, nil
}

func (k Desk) move(ctx context.Context, in Event) (string, error) {
	action, name := in.Str("acao"), strings.ToLower(strings.TrimSpace(in.Str("fase")))
	text, err := workText(in.Str("texto"), 1500)
	if err != nil {
		return "", err
	}
	if text == "" {
		return "", errors.New("Diga a prova, o progresso ou o motivo em texto.")
	}
	w, err := currentWork(k.DB, k.Conversation, k.Requester)
	if err != nil || w == nil || w.Active() == nil {
		return "", errors.New("Não há trabalho aberto nesta thread.")
	}
	p := *w.Active()
	checked := false
	if action == "concluir" {
		if name != p.Name {
			return "", errors.New("A fase atual é " + p.Name + ". Feche uma de cada vez.")
		}
		if p.Proof == proofPlan {
			return "", errors.New("Esta fase fecha com " + ToolPlan + ".")
		}
		// Reading the PR takes seconds, so it stays out of the transaction.
		if checked, err = k.verify(ctx, p, text); err != nil {
			return "", err
		}
	}
	out := ""
	err = k.change(func(tx *sql.Tx, now *Work) error {
		if now == nil || now.ID != w.ID || now.Active() == nil || now.Active().Pos != p.Pos || now.Active().Rounds != p.Rounds {
			return errors.New("O trabalho mudou enquanto a fase era conferida. Veja o estado e tente de novo.")
		}
		stamp := store.Now()
		switch action {
		case "concluir":
			next, err := advance(tx, now, &p, k.Job, "done", text, checked)
			out = "Fase concluída." + next
			return err
		case "pular":
			if p.Proof == proofPlan && now.PlanState == planAsked {
				return errors.New("O plano espera resposta e não pode ser pulado.")
			}
			next, err := advance(tx, now, &p, k.Job, "skipped", text, false)
			out = "Fase pulada." + next
			return err
		case "andamento":
			if _, err := tx.Exec("UPDATE work_phases SET evidence=? WHERE work_id=? AND pos=?", text, now.ID, p.Pos); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE works SET touched=?,updated=? WHERE id=?", k.Job, stamp, now.ID); err != nil {
				return err
			}
			out = "Andamento registrado."
			return workEvent(tx, now.ID, k.Job, "progress", p.Title+": "+text)
		case "voltar":
			back := 0
			for _, one := range now.Phases {
				if one.Name == name && one.Pos < p.Pos {
					back = one.Pos
				}
			}
			if back == 0 {
				return errors.New("Informe uma fase anterior à atual.")
			}
			if _, err := tx.Exec("UPDATE work_phases SET state=CASE WHEN pos=?1 THEN 'active' ELSE 'pending' END,rounds=rounds+(pos=?1),checked=0,evidence='',finished=0,started=CASE WHEN pos=?1 THEN ?2 ELSE 0 END,job_id=?3 WHERE work_id=?4 AND pos>=?1", back, stamp, k.Job, now.ID); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE works SET status=?,note='',touched=?,updated=?,plan_state=CASE WHEN (SELECT proof FROM work_phases WHERE work_id=works.id AND pos=?)=? THEN '' ELSE plan_state END WHERE id=?", Running, k.Job, stamp, back, proofPlan, now.ID); err != nil {
				return err
			}
			out = "De volta à fase " + name + "."
			return workEvent(tx, now.ID, k.Job, "back", name+": "+text)
		case "esperar_dono", "esperar_outro":
			status := WaitsOwner
			if action == "esperar_outro" {
				status = WaitsOther
			}
			if _, err := tx.Exec("UPDATE works SET status=?,note=?,touched=?,updated=? WHERE id=?", status, workCut(text, 400), k.Job, stamp, now.ID); err != nil {
				return err
			}
			out = "Espera registrada. Termine a resposta dizendo o que falta e de quem."
			return workEvent(tx, now.ID, k.Job, "wait", text)
		case "encerrar":
			next, err := closeWork(tx, now, k.Job, Stopped, workCut(text, 400))
			out = "Encerrado." + next
			return err
		}
		return errors.New("Ação desconhecida.")
	})
	return out, err
}

// workText refuses a credential and hides what looks like one. Long paths and
// links are ordinary here, so the strict filter of other texts does not serve.
func workText(v string, limit int) (string, error) {
	v = strings.TrimSpace(v)
	if rules.CredentialShape.MatchString(v) {
		return "", errors.New("O texto parece conter uma credencial. Nada foi registrado. Escreva de novo sem ela.")
	}
	if utf8.RuneCountInString(v) > limit {
		return "", fmt.Errorf("O texto passa de %d caracteres. Resuma.", limit)
	}
	v, _ = rules.MaskText(v)
	return v, nil
}

// Current is the open work of this person in this conversation, or nil.
func (k *Desk) Current() *Work {
	w, err := currentWork(k.DB, k.Conversation, k.Requester)
	if err != nil || w == nil {
		return nil
	}
	w.spec, _ = Find(k.Root, w.Name)
	return w
}

var scratchPath = regexp.MustCompile(`^(/private)?(/tmp|/var/folders)/|/\.claude/projects/[^/]+/memory/`)

// Refuse keeps a specialist that only reads away from the files of a project.
// It also notes the call of the independent reviewer.
func (k *Desk) Refuse(p Event) string {
	in := base.Map(p["input"])
	switch p.Str("tool_name") {
	case "Agent", "Task":
		if in.Str("subagent_type") == Reviewer {
			k.reviewed()
		}
	case "Edit", "Write", "NotebookEdit":
		w := k.Current()
		if w == nil || w.Touched != k.Job || !w.spec.Reads {
			return ""
		}
		target := in.Str("file_path")
		if target == "" {
			target = in.Str("notebook_path")
		}
		target = filepath.Clean(target)
		if scratchPath.MatchString(target) || strings.HasPrefix(target, filepath.Clean(os.TempDir())+"/") {
			return ""
		}
		return "O especialista " + w.Name + " só lê, e este arquivo não é temporário. Se quem pediu quer a alteração, abra um trabalho de desenvolvedor com " + ToolOpen + ". Senão, registre a sugestão na resposta."
	}
	return ""
}

// reviewed notes that the independent reviewer was called, which is what
// closes a review phase.
func (k *Desk) reviewed() {
	_ = store.Tx(k.DB, func(tx *sql.Tx) error {
		w, err := currentWork(tx, k.Conversation, k.Requester)
		if err != nil || w == nil {
			return err
		}
		return workEvent(tx, w.ID, k.Job, "review", "")
	})
}
