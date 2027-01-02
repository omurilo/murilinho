package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"murilinho/internal/access"
	"murilinho/internal/approval"
	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/models"
	"murilinho/internal/review"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

// attempt is one execution of a request: open, load, ask the engine and save.
// Who may do what is decided in policy.go, and the result is saved in outcome.go.
type attempt struct {
	r                          Runtime
	j                          Job
	e                          Event
	run                        int64
	start                      float64
	role                       role
	mode, notes, grant, shared string
	permission                 bool   // the owner confirmed a tool permission in the review
	cause                      string // why it stops for review, empty when it went well
	voice                      *narrator
	gate                       *gate.Gate
	works                      *works.Desk // nil when the request does not use works
}

type engineResult struct {
	session, answer string
	usage           map[string]int
}

func (r Runtime) perform(ctx context.Context, j Job) (string, error) {
	e := j.Events[len(j.Events)-1]
	e["thread_ts"] = event.Thread(j.Events[0])
	if j.Reason == "review_resume" {
		e["_review_resume"] = true
	}
	a := &attempt{r: r, j: j, e: e, start: store.Now()}
	if err := a.open(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer r.trackAgent(ctx, j, a.run, e, cancel)()
	defer a.beat()()
	a.role = r.roleOf(j, e, a.mode)
	if a.role.guest || a.role.peer {
		a.j.Session, a.j.Since = "", ""
	}
	a.works = a.desk()
	a.voice = r.narrate(e)
	defer a.voice.start()()
	a.gate = gate.New(r.DB, r.Root, j.Motor, j.ID, a.run, func(label, proposal string) error { return approval.Alert(r.DB, j.ID, a.run, label, proposal) })
	history, err := a.load(ctx)
	var out engineResult
	if err == nil {
		out, err = a.ask(ctx, history)
	}
	answer, err := a.finish(ctx, out, err)
	if answer == "" && err == nil {
		// Only a delivery changes the reaction, and silence delivers nothing.
		var quiet bool
		if r.DB.QueryRow("SELECT status='done' FROM jobs WHERE id=?", j.ID).Scan(&quiet) == nil && quiet {
			for _, e := range j.Events {
				r.mark(ctx, slack.Client{Root: r.Root}, e, false)
			}
		}
	}
	return answer, err
}

func (a *attempt) open() error {
	j := a.j
	return store.Tx(a.r.DB, func(tx *sql.Tx) error {
		res, err := tx.Exec("INSERT INTO job_runs(job_id,worker,started,heartbeat,stage) VALUES(?,?,?,?,'Lendo contexto')", j.ID, j.Slot, a.start, a.start)
		if err != nil {
			return err
		}
		if a.run, err = res.LastInsertId(); err != nil {
			return err
		}
		err = tx.QueryRow("SELECT mode,notes,tool_permission_confirmed FROM job_reviews WHERE job_id=?", j.ID).Scan(&a.mode, &a.notes, &a.permission)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if !peerEvent(a.e) && !j.Background && a.mode != "reconcile" && j.Reason != "legacy_unverified" {
			_, err = tx.Exec("INSERT OR REPLACE INTO live_turns VALUES(?,?,?,?,0)", j.ID, a.run, j.Motor, a.start)
			return err
		}
		return nil
	})
}

func (a *attempt) beat() func() {
	stop := make(chan struct{})
	go func() {
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				_, _ = a.r.DB.Exec("UPDATE job_runs SET heartbeat=? WHERE id=? AND finished IS NULL", store.Now(), a.run)
			}
		}
	}()
	return func() { close(stop) }
}

// key is where the shared context of this request lives. Only the owner's own
// turn writes to the context of the conversation.
func (a *attempt) key() string {
	key := a.j.Conversation
	if a.role.guest {
		key = fmt.Sprintf("guest:%d", a.j.ID)
	}
	if a.role.peer {
		key = fmt.Sprintf("peer:%d", a.j.ID)
	}
	if a.j.Background {
		key = fmt.Sprintf("%s:background:%d", key, a.j.ID)
	}
	return key
}

func (a *attempt) load(ctx context.Context) ([]Event, error) {
	history, err := a.r.History(ctx, a.e, a.j.Since)
	if err != nil {
		a.cause = "context:unavailable"
		var slackErr *slack.Problem
		if errors.As(err, &slackErr) {
			a.cause = "context:" + slackErr.Code
		}
		return nil, err
	}
	if err = store.Tx(a.r.DB, a.prepare); err != nil {
		a.cause = "authorization:invalid"
	}
	return history, err
}

func (a *attempt) prepare(tx *sql.Tx) error {
	j, e := a.j, a.e
	if _, err := tx.Exec("INSERT INTO job_reviews(job_id,context_access,context_checked_at) VALUES(?,?,?) ON CONFLICT(job_id) DO UPDATE SET context_access=excluded.context_access,context_checked_at=excluded.context_checked_at", j.ID, e.Str("_context_access"), store.Now()); err != nil {
		return err
	}
	if err := tx.QueryRow("SELECT coalesce(model,?) FROM jobs WHERE id=?", j.Model, j.ID).Scan(&a.j.Model); err != nil {
		return err
	}
	if err := tx.QueryRow("SELECT coalesce((SELECT state_json FROM shared_handoffs WHERE conversation=?),'{}')", a.key()).Scan(&a.shared); err != nil {
		return err
	}
	if a.role.peer {
		var response string
		if err := tx.QueryRow("SELECT response FROM jobs WHERE id=? AND conversation=? AND kind='request' AND status='done' AND json_extract(event,'$.user')=?", e.Str("_peer"), event.Conversation(e), event.Owner).Scan(&response); err != nil {
			return err
		}
		a.shared = base.JSON(Event{"resposta_para_revisao": base.SafeText(response, 12000)})
		if e.Has("_test_review") && a.mode != "reconcile" && j.Reason != "legacy_unverified" && !j.Background {
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM jobs j JOIN review_outcomes o ON o.job_id=j.id WHERE j.id=? AND j.conversation=? AND j.status='done' AND o.outcome='completed' AND json_extract(j.event,'$._duo')=1 AND json_extract(j.event,'$._test_review')=1 AND json_extract(j.event,'$.delivery_ts')=?)`, e.Str("_peer"), j.Conversation, e.Str("ts")).Scan(&a.role.tests); err != nil {
				return err
			}
		}
	}
	if a.role.build {
		if err := access.Audit(tx, "use", e.Str("user"), access.Build, 0, event.Key(e)); err != nil {
			return err
		}
	}
	if a.role.readOnly {
		return nil
	}
	var err error
	a.grant, err = approval.Consume(tx, j.ID, a.run)
	return err
}

func (a *attempt) instructions(ctx context.Context, history []Event) string {
	r, j, e, who := a.r, a.j, a.e, a.role
	// A reader gets the read-only wording and no message tool.
	prompt := r.prompt(j, history, a.shared, a.notes, a.permission, who.readOnly || who.reader && !who.build) + a.grant
	if j.Reason == "review_resume" && !who.readOnly {
		if review.LapsedBefore(r.DB, j.ID) {
			prompt += review.RenewPrompt
		}
		if review.StoppedByTime(r.DB, j.ID) {
			prompt += review.TimePrompt
		}
	}
	switch {
	case who.build:
		prompt += buildPrompt(r.Root, e, j.ID)
	case who.reader:
		prompt += "\nPEDIDO DELEGADO. O controlador confirmou que o proprietário deu a <@" + e.Str("user") + "> o acesso leitura. Atenda só com consultas: não altere estado em nenhum sistema, não envie mensagens, não leia nem revele segredos, não mude regras. Cada ferramenta passa pelo controlador. Se o pedido exigir alteração, não tente: explique que isso depende do proprietário e use outcome blocked."
	case who.guest:
		prompt += "\nPEDIDO DE TERCEIRO SEM ACESSO. Você está sem ferramentas. Responda o que souber pelo contexto. Se a pessoa pedir uma ação ou uma consulta que exija ferramentas, diga que avisou o proprietário para ele decidir, e use outcome blocked."
	}
	if who.files() {
		found := attachment.Collect(e, history)
		if len(found) > 0 {
			_, _ = r.DB.Exec("UPDATE job_runs SET stage='Baixando anexos' WHERE id=?", a.run)
		}
		s := slack.Client{Root: r.Root}
		files, err := attachment.Download(ctx, s, s.Do, j.ID, found)
		if err != nil {
			files = []Event{{"error": "não foi possível preparar a pasta de anexos"}}
		}
		prompt += attachment.Prompt(r.Root, j.ID, files)
	}
	return prompt + a.credentials() + a.workPrompt()
}

// credentials goes only to a request of the owner that uses tools.
func (a *attempt) credentials() string {
	if who := a.role; who.guest || who.reader || who.readOnly || who.isolated || who.peer || a.j.Background || !event.FromOwner(a.e) {
		return ""
	}
	return credentialsPrompt(a.r.Root)
}

func (a *attempt) ask(ctx context.Context, history []Event) (out engineResult, err error) {
	r, j := a.r, a.j
	req := engine.Request{Root: r.Root, Motor: j.Motor, Session: j.Session, Model: models.Run(r.DB, j.Motor, j.Model), Subagents: models.Subagent(r.DB, j.Conversation, j.Motor), Prompt: a.instructions(ctx, history)}
	if a.works != nil {
		req.Agents = works.Agents(req.Model, models.Planner(r.DB, j.Conversation, j.Motor))
		req.Refuse = a.refuse
	}
	req.ReadAgents = []string{works.Reviewer, works.Planner}
	req.Shown = func(method string, p Event) bool { label, _ := approval.Details(method, p); return label != "" }
	req.Observe = func(v Event) error { a.voice.hear(v); return r.observe(j.ID, a.run, v) }
	req.Denied = func() string {
		switch {
		case a.gate.Danger:
			return gate.DangerReply
		case review.Lapsed(r.DB, a.run):
			return review.LapsedReply
		}
		return ""
	}
	turn, stopTurn := context.WithCancel(ctx)
	defer stopTurn()
	stopMessages := a.permit(ctx, stopTurn, &req)
	if _, err = r.DB.Exec("UPDATE job_runs SET stage='Executando IA',prompt_chars=? WHERE id=?", len([]rune(req.Prompt)), a.run); err == nil {
		out.session, out.answer, out.usage, err = r.Execute(turn, req)
		if err == nil {
			out, err = a.settle(turn, req, out)
		}
	}
	stopMessages()
	if err != nil {
		a.cause = "transport:transport_error"
	}
	return out, err
}

func (a *attempt) ack(id, state string) error {
	return store.Tx(a.r.DB, func(tx *sql.Tx) error { return ackControl(tx, a.j.ID, id, state) })
}
