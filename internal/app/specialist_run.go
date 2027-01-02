package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"murilinho/internal/access"
	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/models"
	"murilinho/internal/review"
	"murilinho/internal/works"
)

// desk decides whether a request uses works. Consultations, second opinions
// and requests that run beside another one never move the work of the thread.
func (a *attempt) desk() *works.Desk {
	j, who := a.j, a.role
	if who.readOnly || who.tests || j.Consult || j.Parallel || j.Background || a.e.Str("user") == "" {
		return nil
	}
	may := ""
	switch {
	case who.build:
		may = access.Build
	case who.guest || event.OwnerPresent(a.e):
		// Someone else with the owner watching gets no more than a reader.
		may = access.Read
	}
	return &works.Desk{
		DB: a.r.DB, Root: a.r.Root, Job: j.ID, Access: may, ReadPull: readPull,
		Conversation: event.Conversation(a.e), Requester: a.e.Str("user"), Reminder: a.e.Has("_reminder"),
		Planner: func() bool {
			var model string
			_ = a.r.DB.QueryRow("SELECT coalesce(model,'') FROM jobs WHERE id=?", j.ID).Scan(&model)
			return a.planned(model, event.Conversation(a.e))
		},
	}
}

// planned reports whether the plan goes to a model other than the request's.
func (a *attempt) planned(model, conversation string) bool {
	return works.Planning(models.Run(a.r.DB, a.j.Motor, model), models.Planner(a.r.DB, conversation, a.j.Motor))
}

// readPull tells the works what GitHub says about a PR.
func readPull(ctx context.Context, link string) works.Pull { return pullOf(readPR(ctx, link)) }

func pullOf(pr Event) works.Pull {
	ci, _ := prState(pr)
	return works.Pull{State: pr.Str("state"), Failed: strings.HasPrefix(ci, "CI falhou"), Running: strings.HasPrefix(ci, "CI em andamento")}
}

// refuse adds to the rule of the works the folder of answers of the request.
func (a *attempt) refuse(method string, p Event) string {
	if attachment.OutboxWrite(a.r.Root, a.j.ID, method, p) {
		return ""
	}
	return a.works.Refuse(p)
}

func (a *attempt) workPrompt() string {
	if a.works == nil {
		return ""
	}
	list, _ := works.Catalog(a.r.Root)
	return works.Prompt(list, a.works.Access, a.works.Current(), a.planned(a.j.Model, a.j.Conversation))
}

// The engine sometimes answers with the work half way. It gets one chance to
// go on or to say what it waits for, instead of leaving the owner to ask.
const settlePrompt = `AVISO DO CONTROLADOR, não é mensagem de quem pediu. O trabalho #%d ainda está na fase %s e não está registrado como esperando alguém. Tua resposta ainda não foi publicada.
- Se dá para continuar dentro do que foi pedido, continue agora.
- Se depende de alguém, registre com %s e diga de quem na resposta.
- Se ele terminou ou não faz mais sentido, feche a fase ou encerre.
Se a resposta que você já escreveu continua certa e completa, responda só MANTER. Senão, escreva a resposta final inteira, com o bloco de contexto, porque só ela será publicada.`

func (a *attempt) settle(ctx context.Context, req engine.Request, out engineResult) (engineResult, error) {
	if a.works == nil || out.session == "" || ctx.Err() != nil || a.gate.Danger {
		return out, nil
	}
	w := a.works.Current()
	if w == nil || w.Status != works.Running || w.Touched != a.j.ID || w.Active() == nil {
		return out, nil
	}
	req.Session, req.Prompt = out.session, fmt.Sprintf(settlePrompt, w.ID, w.Active().Name, works.ToolPhase)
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
		if a.gate.Danger || ctx.Err() != nil || review.Lapsed(a.r.DB, a.run) || errors.As(err, &pe) && base.In(pe.Reason, "approval_required", "computer_use", "permission_denied") {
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

var specialistCmd = regexp.MustCompile(`^especialistas?(?: ([a-zà-ú][a-zà-ú0-9-]{1,29}))?$`)

// workFooter tells, under the answer, which specialist led it and where the
// work stands. It is also how the owner notices a wrong choice.
func (a *attempt) workFooter() string {
	if a.works == nil {
		return ""
	}
	w := works.Led(a.r.DB, event.Conversation(a.e), a.e.Str("user"), a.j.ID)
	if w == nil {
		return ""
	}
	return "\n\n_" + works.Line(w) + "_"
}

func specialistCommand(tx *sql.Tx, root string, id int64, e Event, name string) (string, error) {
	inThread := e.Str("thread_ts") != "" && e.Str("thread_ts") != e.Str("ts")
	return works.Command(tx, root, event.Conversation(e), e.Str("user"), id, inThread, name)
}
