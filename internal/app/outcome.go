package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"murilinho/internal/access"
	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/review"
	"murilinho/internal/store"
)

// stopCause names why the attempt stops. Empty means a valid answer.
const (
	causeEmpty   = "transport:empty_response"
	causeRefused = "approval:manual_required"
)

// refusedAnswer closes a request whose action was blocked.
func refusedAnswer(e Event) string {
	if !event.FromOwner(e) {
		return "Essa ação não foi autorizada, então parei aqui. Ela não foi executada."
	}
	return "Bloqueado: essa ação não foi executada e parei aqui. O que eu fiz antes dela continua feito. Para seguir de outro jeito, responda nesta conversa."
}

// maySilence accepts no answer only where the bot was just mentioned among
// other people, and only if the engine says that nothing was asked. Whoever
// talks to the bot always gets an answer.
func (a *attempt) maySilence(handoff Event) bool {
	ch := a.e.Str("channel")
	return !a.j.Background && a.mode != "reconcile" && !strings.HasPrefix(ch, "D") && !event.OwnerHome(ch) && handoff.Str("outcome") == "completed" && handoff.Str("summary") != ""
}

func (a *attempt) stopCause(err error, public string) string {
	cause := a.cause
	if err == nil && public == "" {
		cause = causeEmpty
	}
	var pe *engine.Error
	if errors.As(err, &pe) {
		switch pe.Reason {
		case "quota":
			cause = "quota"
		case "approval_required":
			cause = causeRefused
		case "computer_use":
			cause = "tool_permission:computer_use"
		case engine.ReasonTime:
			cause = review.CauseTime
		default:
			cause = "transport:" + pe.Reason
		}
	}
	if err != nil && a.gate.Danger {
		cause = gate.CauseDanger
	}
	if err != nil && cause != "quota" && cause != gate.CauseDanger && review.Lapsed(a.r.DB, a.run) {
		cause = review.CauseLapsed
	}
	if a.mode == "reconcile" && cause == "" {
		cause = "reconciled"
	}
	return cause
}

func (a *attempt) finish(ctx context.Context, out engineResult, err error) (string, error) {
	r, j := a.r, a.j
	public, handoff := splitHandoff(out.answer)
	var outbox []attachment.File
	if err == nil && a.role.files() {
		var held []string
		outbox, held = attachment.Outbox(r.Root, j.ID)
		if len(held) > 0 {
			public = strings.TrimSpace(public + "\n\n" + strings.Join(held, "\n"))
		}
		if public == "" && len(outbox) > 0 {
			public = "Segue o arquivo."
		}
	}
	cause := a.stopCause(err, public)
	switch {
	case cause == causeRefused && review.Denied(r.DB, a.run):
		// Somebody read the action and said no. That is an answer, not a failure.
		cause, public, handoff = "", refusedAnswer(a.e), Event{"outcome": "blocked", "summary": "O pedido parou porque a última ação pedida foi bloqueada. Ela não foi executada."}
	case cause == causeEmpty && err == nil && len(outbox) == 0 && a.maySilence(handoff):
		cause = ""
	}
	if cause == "" && public != "" {
		public += a.workFooter()
	}
	if j.Background && public != "" {
		public = fmt.Sprintf("Consulta #%d · %s", j.ID, public)
	}
	var resetAt float64
	var pe *engine.Error
	if errors.As(err, &pe) {
		resetAt = pe.ResetAt
	}
	if cause == "quota" && resetAt <= store.Now() && j.Motor == "codex" && r.Reset != nil {
		if reset := r.Reset(ctx, r.Root); reset > store.Now() {
			resetAt = reset
		}
	}
	return public, store.Tx(r.DB, func(tx *sql.Tx) error {
		return a.save(tx, out, cause, public, handoff, outbox, resetAt)
	})
}

func (a *attempt) save(tx *sql.Tx, out engineResult, cause, public string, handoff Event, outbox []attachment.File, resetAt float64) error {
	j, now := a.j, store.Now()
	var stopped, tools bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM agent_stops WHERE run=?)", a.run).Scan(&stopped); err != nil {
		return err
	}
	if stopped {
		cause = "agent:stopped"
	}
	var checkpoint string
	if err := tx.QueryRow("SELECT tool_seen,coalesce(session_id,'') FROM job_runs WHERE id=?", a.run).Scan(&tools, &checkpoint); err != nil {
		return err
	}
	sid := out.session
	if sid == "" {
		sid = checkpoint
	}
	stage := "Resposta recebida"
	if cause != "" {
		stage = "Execução interrompida"
	}
	if _, err := tx.Exec("UPDATE job_runs SET finished=?,heartbeat=?,session_id=nullif(?,''),usage_json=nullif(?,'null'),stage=? WHERE id=?", now, now, sid, base.JSON(out.usage), stage, a.run); err != nil {
		return err
	}
	if err := finishControls(tx, j.ID, cause == ""); err != nil {
		return err
	}
	if cause == "quota" {
		known, reset := resetAt > now, resetAt
		if !known {
			reset = now + 1800
		}
		if _, err := tx.Exec("INSERT INTO engine_pauses(motor,until_at,known) VALUES(?,?,?) ON CONFLICT(motor) DO UPDATE SET until_at=max(until_at,excluded.until_at),known=excluded.known", j.Motor, reset, known); err != nil {
			return err
		}
		switch {
		case tools && sid == "":
			cause = "quota_without_checkpoint"
		case a.grant != "":
			cause = "quota:authorization_consumed"
		default:
			_, err := tx.Exec("UPDATE jobs SET status='retry_wait',error='quota',not_before=?,updated=? WHERE id=?", reset, now, j.ID)
			return err
		}
	}
	if cause != "" {
		if _, err := tx.Exec("UPDATE jobs SET status='needs_review',error=?,updated=? WHERE id=?", cause, now, j.ID); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE job_reviews SET last_error=?,version=version+1,mode='resume',result=CASE WHEN ?='reconciled' THEN ? ELSE result END WHERE job_id=?", cause, cause, base.SafeText(public, 2000), j.ID); err != nil {
			return err
		}
		if err := review.Record(tx, j.ID, a.run, cause); err != nil {
			return err
		}
		return notifyReview(tx, j, cause)
	}
	return a.saveAnswer(tx, sid, public, handoff, outbox, now)
}

func (a *attempt) saveAnswer(tx *sql.Tx, sid, public string, handoff Event, outbox []attachment.File, now float64) error {
	j, e, who, key := a.j, a.e, a.role, a.key()
	if _, err := tx.Exec("DELETE FROM engine_pauses WHERE motor=? AND until_at<=?", j.Motor, a.start); err != nil {
		return err
	}
	if sid != "" && !who.peer && !j.Background && !j.Parallel && !who.guest {
		if _, err := tx.Exec("INSERT OR REPLACE INTO sessions(conversation,motor,session_id,last_ts) SELECT ?,?,?,coalesce(json_extract(input_events,'$[#-1].ts'),?) FROM jobs WHERE id=?", key, j.Motor, sid, e.Str("ts"), j.ID); err != nil {
			return err
		}
	}
	if handoff.Str("summary") == "" {
		handoff["summary"] = base.SafeText(public, 600)
	}
	if handoff.Str("objective") == "" {
		handoff["objective"] = base.SafeText(e.Str("text"), 300)
	}
	outcome := handoff.Str("outcome")
	if _, err := tx.Exec("INSERT INTO shared_handoffs VALUES(?,1,?,?,?,?) ON CONFLICT(conversation) DO UPDATE SET revision=revision+1,job_id=excluded.job_id,writer_motor=excluded.writer_motor,updated=excluded.updated,state_json=json_patch(state_json,excluded.state_json)", key, j.ID, j.Motor, now, base.JSON(handoff)); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO review_outcomes VALUES(?,?)", j.ID, outcome); err != nil {
		return err
	}
	if !who.readOnly {
		if err := recordProject(tx, e, j.ID, handoff); err != nil {
			return err
		}
	}
	if who.guest && !j.Background && outcome == "blocked" && access.Guest(e) {
		if err := ownerAsk(tx, j, e); err != nil {
			return err
		}
	}
	if err := attachment.Queue(tx, j.ID, outbox); err != nil {
		return err
	}
	status := "ready"
	if public == "" {
		status = "done" // silence: there is nothing to deliver
	}
	_, err := tx.Exec("UPDATE jobs SET status=?,response=?,error=NULL,updated=? WHERE id=? AND status='running'", status, public, now, j.ID)
	return err
}
