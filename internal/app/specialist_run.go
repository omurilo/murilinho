package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

// desk decides whether a request uses works. Consultations, second opinions
// and requests that run beside another one never move the work of the thread.
func (a *attempt) desk() *workDesk {
	j, who := a.j, a.role
	if who.readOnly || who.tests || j.Consult || j.Parallel || j.Background || a.e.Str("user") == "" {
		return nil
	}
	access := ""
	switch {
	case who.build:
		access = capBuild
	case who.guest || ownerPresent(a.e):
		// Someone else with the owner watching gets no more than a reader.
		access = capRead
	}
	return &workDesk{db: a.r.DB, root: a.r.Root, motor: j.Motor, job: j.ID, origin: a.e, access: access, readPR: readPR}
}

func (k *workDesk) current() *work {
	w, err := currentWork(k.db, eventConversation(k.origin), k.origin.Str("user"))
	if err != nil || w == nil {
		return nil
	}
	w.spec, _ = findSpecialist(k.root, w.name)
	return w
}

func (a *attempt) workPrompt() string {
	if a.works == nil {
		return ""
	}
	list, _ := specialists(a.r.Root)
	model := runModel(a.r.DB, a.j.Motor, a.j.Model)
	planner := planning(model, plannerModel(a.r.DB, a.j.Conversation, a.j.Motor))
	return specialistPrompt(list, a.works.access, a.works.current(), planner)
}

var scratchPath = regexp.MustCompile(`^(/private)?(/tmp|/var/folders)/|/\.claude/projects/[^/]+/memory/`)

// refuse keeps a specialist that only reads away from the files of a project.
// It also notes the call of the independent reviewer.
func (k *workDesk) refuse(method string, p Event) string {
	in := base.Map(p["input"])
	switch p.Str("tool_name") {
	case "Agent", "Task":
		if in.Str("subagent_type") == reviewAgent {
			workReview(k.db, k.job, k.origin)
		}
	case "Edit", "Write", "NotebookEdit":
		w := k.current()
		if w == nil || w.touched != k.job || !w.spec.reads {
			return ""
		}
		target := in.Str("file_path")
		if target == "" {
			target = in.Str("notebook_path")
		}
		target = filepath.Clean(target)
		if scratchPath.MatchString(target) || strings.HasPrefix(target, filepath.Clean(os.TempDir())+"/") || outboxWrite(k.root, k.job, method, p) {
			return ""
		}
		return "O especialista " + w.name + " só lê, e este arquivo não é temporário. Se quem pediu quer a alteração, abra um trabalho de desenvolvedor com " + workOpen + ". Senão, registre a sugestão na resposta."
	}
	return ""
}

// The engine sometimes answers with the work half way. It gets one chance to
// go on or to say what it waits for, instead of leaving the owner to ask.
const settlePrompt = `AVISO DO CONTROLADOR, não é mensagem de quem pediu. O trabalho #%d ainda está na fase %s e não está registrado como esperando alguém. Tua resposta ainda não foi publicada.
- Se dá para continuar dentro do que foi pedido, continue agora.
- Se depende de alguém, registre com %s e diga de quem na resposta.
- Se ele terminou ou não faz mais sentido, feche a fase ou encerre.
Se a resposta que você já escreveu continua certa e completa, responda só MANTER. Senão, escreva a resposta final inteira, com o bloco de contexto, porque só ela será publicada.`

func (a *attempt) settle(ctx context.Context, req engine.Request, out engineResult) (engineResult, error) {
	if a.works == nil || out.session == "" || ctx.Err() != nil || a.gate.danger {
		return out, nil
	}
	w := a.works.current()
	if w == nil || w.status != workRunning || w.touched != a.j.ID || w.active() == nil {
		return out, nil
	}
	req.Session, req.Prompt = out.session, fmt.Sprintf(settlePrompt, w.id, w.active().name, workPhase)
	session, answer, usage, err := a.r.Execute(ctx, req)
	for k, v := range usage {
		if out.usage == nil {
			out.usage = map[string]int{}
		}
		out.usage[k] += v
	}
	if err != nil {
		// Something the owner must see stops the request as always. Otherwise
		// the answer already given is still good.
		var pe *engine.Error
		if a.gate.danger || ctx.Err() != nil || approvalLapsed(a.r.DB, a.run) || errors.As(err, &pe) && base.In(pe.Reason, "approval_required", "computer_use", "permission_denied") {
			return out, err
		}
		return out, nil
	}
	if session != "" {
		out.session = session
	}
	if text, _ := splitHandoff(answer); strings.Trim(strings.ToUpper(text), " .*`\n") != "MANTER" && text != "" {
		out.answer = answer
	}
	return out, nil
}

// workFooter tells, under the answer, which specialist led it and where the
// work stands. It is also how the owner notices a wrong choice.
func (a *attempt) workFooter() string {
	if a.works == nil {
		return ""
	}
	w, err := readWork(a.r.DB, "WHERE conversation=? AND requester=? AND touched=? ORDER BY CASE WHEN status IN ('done','stopped') THEN 1 ELSE 0 END,id DESC LIMIT 1", eventConversation(a.e), a.e.Str("user"), a.j.ID)
	if err != nil {
		return ""
	}
	return "\n\n_" + workLine(w) + "_"
}

func specialistTitle(name string) string {
	r := []rune(name)
	if len(r) == 0 {
		return ""
	}
	return strings.ToUpper(string(r[:1])) + string(r[1:])
}

func workLine(w *work) string {
	out := specialistTitle(w.name) + " · "
	p := w.active()
	switch {
	case w.status == workDone:
		return out + "trabalho concluído"
	case w.status == workStopped:
		return out + "trabalho encerrado"
	case p == nil:
		return out + "sem fase"
	}
	out += fmt.Sprintf("%d de %d, %s", p.pos, len(w.phases), strings.ToLower(p.title))
	switch w.status {
	case workOwner:
		out += " · esperando você"
	case workOther:
		out += " · esperando outra pessoa"
	}
	return out
}

// workPlan turns the phases into the steps of the progress card.
func workTasks(w *work, now string) []Event {
	var out []Event
	for _, p := range w.phases {
		status := map[string]string{"pending": "pending", "active": "in_progress", "done": "complete", "skipped": "complete"}[p.state]
		title := p.title
		switch {
		case p.state == "skipped":
			title += " · pulada"
		case p.state == "active" && now != "":
			title += " · " + now
		}
		out = append(out, Event{"task_id": fmt.Sprintf("phase_%d", p.pos), "title": title, "status": status})
	}
	return out
}

// jobWork is the open work that a request moved, if any.
func (r Runtime) jobWork(job int64) *work {
	w, err := readWork(r.DB, "WHERE touched=? AND status NOT IN ('done','stopped') ORDER BY id DESC LIMIT 1", job)
	if err != nil {
		return nil
	}
	return w
}

var specialistCmd = regexp.MustCompile(`^especialistas?(?: ([a-zà-ú][a-zà-ú0-9-]{1,29}))?$`)

func specialistCommand(tx *sql.Tx, root string, id int64, e Event, name string) (string, error) {
	list, problems := specialists(root)
	w, err := currentWork(tx, eventConversation(e), e.Str("user"))
	if err != nil {
		return "", err
	}
	if name == "" || name == "status" {
		out := "Especialistas"
		for _, s := range list {
			out += "\n• " + s.name + " · " + s.when
		}
		for _, p := range problems {
			out += "\n⚠️ Não usei " + p
		}
		if w != nil {
			return out + "\n\nNesta thread: " + workLine(w) + ". Para trocar, envie especialista NOME. Para encerrar, especialista nenhum.", nil
		}
		return out + "\n\nEu escolho pelo pedido. Para escolher você, envie especialista NOME na thread.", nil
	}
	if name == "nenhum" || name == "encerrar" {
		if w == nil {
			return "Nenhum trabalho aberto nesta thread.", nil
		}
		_, err := closeWork(tx, w, id, workStopped, "encerrado por quem pediu")
		return "Trabalho encerrado. Os próximos pedidos daqui seguem sem fases, a menos que um novo trabalho comece.", err
	}
	s, ok := specialist{}, false
	for _, one := range list {
		if one.name == name {
			s, ok = one, true
		}
	}
	if !ok {
		return "Não conheço o especialista " + name + ". Envie especialistas para ver a lista.", nil
	}
	if e.Str("thread_ts") == "" || e.Str("thread_ts") == e.Str("ts") {
		return "Envie especialista " + name + " dentro da thread do trabalho.", nil
	}
	switch {
	case w == nil:
		_, err = createWork(tx, eventConversation(e), e.Str("user"), id, 0, "", s)
	case w.name == name:
		return "Este trabalho já está com o especialista " + name + ".", nil
	default:
		err = switchWork(tx, w, id, s)
	}
	return "Especialista " + name + " nesta thread, a partir do próximo pedido. As fases começam do início.", err
}
