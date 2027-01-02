package app

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
)

// A request that ran out of time is not a failure of what it was doing. It
// stops with its own cause, and the notice offers to continue.
const (
	causeTime    = "run:time_limit"
	timeNotice   = "O tempo da execução acabou: 30 minutos sem atividade do motor ou 3 horas no total. O trabalho até aqui está salvo."
	timePrompt   = "\nTEMPO_ESGOTADO. A execução anterior deste pedido parou pelo limite de tempo, e o proprietário mandou continuar. Confira o estado atual da última etapa, que pode ter terminado depois, e siga dali sem repetir o que já foi feito. Isto não autoriza nenhuma ação: as aprovações valem como antes."
	continueText = "▶️ Pedido #%d retomado do ponto em que parou"
)

// stoppedByTime reports whether the previous run of a request ran out of time.
func stoppedByTime(db *sql.DB, job int64) bool {
	var ok bool
	return db.QueryRow("SELECT last_error=? FROM job_reviews WHERE job_id=?", causeTime, job).Scan(&ok) == nil && ok
}

func continueBlocks(text string, job int64) []Event {
	value := strconv.FormatInt(job, 10)
	return []Event{
		{"type": "markdown", "text": text},
		{"type": "actions", "block_id": "continue_" + value, "elements": []Event{{"type": "button", "action_id": "run_continue", "text": Event{"type": "plain_text", "text": "Continuar", "emoji": false}, "value": value, "style": "primary"}}},
	}
}

// continueClick puts the request back in the queue. It grants nothing: what
// asked for approval before asks again.
func continueClick(ctx context.Context, db *sql.DB, p Event) Event {
	a, user := approval.Click(p)
	channel, ts := base.Map(p["channel"]).Str("id"), base.Map(p["container"]).Str("message_ts")
	if a == nil || db == nil || user != event.Owner || !event.OwnerHome(channel) || a.Str("action_id") != "run_continue" {
		return nil
	}
	v := a.Str("value")
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != v || a.Str("block_id") != "continue_"+v {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	var last bool
	if tx.QueryRow("SELECT key=(SELECT key FROM review_notifications WHERE job_id=?1 ORDER BY created DESC,rowid DESC LIMIT 1) FROM review_notifications WHERE job_id=?1 AND reason=?2 AND message_ts=?3", id, causeTime, ts).Scan(&last) != nil {
		return nil
	}
	job, err := store.One(tx, "SELECT * FROM jobs WHERE id=?", id)
	if err != nil || job == nil || !event.FromOwner(base.Parse(job.Str("event"))) {
		return nil
	}
	reply := func(text string) Event {
		return Event{"channel": channel, "ts": ts, "text": text, "blocks": []Event{}}
	}
	if !last || job.Str("status") != "needs_review" || job.Str("error") != causeTime {
		return reply(fmt.Sprintf("O pedido #%d já andou ou foi encerrado.", id))
	}
	var run int64
	var older bool
	if tx.QueryRow("SELECT max(id) FROM job_runs WHERE job_id=?", id).Scan(&run) != nil ||
		tx.QueryRow("SELECT EXISTS(SELECT 1 FROM execution_steps WHERE job_id=? AND run_id!=? AND may_mutate=1 AND status='completed' AND verified_at IS NULL)", id, run).Scan(&older) != nil {
		return nil
	}
	why, err := resumeChecks(tx, job, false)
	if err != nil {
		return nil
	}
	if older {
		why = "Há etapas anteriores para conferir em Detalhes no painel."
	}
	if why != "" {
		return reply(fmt.Sprintf("Não dá para continuar o pedido #%d por aqui. %s", id, why))
	}
	note := "Continuação após o limite de tempo, pelo proprietário no Slack. As etapas concluídas e o resultado estão na sessão."
	now := store.Now()
	if store.Exec(tx, "INSERT OR REPLACE INTO history_acceptance VALUES(?,?)", id, now) != nil ||
		store.Exec(tx, "UPDATE execution_steps SET verified_at=?,verified_note=? WHERE job_id=? AND run_id=? AND may_mutate=1 AND status='completed' AND verified_at IS NULL", now, note, id, run) != nil ||
		enqueueReview(tx, job, 0, "resume") != nil ||
		store.Exec(tx, "INSERT INTO review_audit(job_id,at,action,notes) VALUES(?,?,'continue',?)", id, now, note) != nil || tx.Commit() != nil {
		return nil
	}
	return reply(fmt.Sprintf(continueText, id))
}
