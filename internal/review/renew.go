package review

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
)

// An approval nobody answered is not a refusal. The request stops with its own
// cause, the Slack message loses the dead buttons and offers a renewal.
const (
	CauseLapsed  = "approval:expired"
	LapsedReply  = "A aprovação venceu sem resposta do proprietário. Ele não negou a ação. Nada foi executado. Não tente por outro caminho. O pedido para aqui e continua quando ele renovar."
	RenewPrompt  = "\nAPROVACAO_VENCIDA. A última aprovação deste pedido venceu sem resposta. O proprietário não negou a ação e retomou o pedido. Se ela ainda for necessária, solicite de novo a mesma ação pela ferramenta normal, e o controlador pede a aprovação outra vez. Isto não autoriza a ação."
	RenewNotice  = "⏰ Este pedido de aprovação venceu sem resposta. A ação não foi executada."
	ClosedNotice = "⏰ Este pedido de aprovação não vale mais. A ação não foi executada."
)

// Lapsed reports whether the last tool approval of a run ran out of time.
func Lapsed(db *sql.DB, run int64) bool {
	var ok bool
	return db.QueryRow("SELECT status='expired' AND expires_at<=? FROM task_authorizations WHERE provider_run_id=? AND scope=? ORDER BY id DESC LIMIT 1", store.Now(), run, approval.ToolScope).Scan(&ok) == nil && ok
}

// Denied reports whether a person refused the last tool approval of a run.
func Denied(db *sql.DB, run int64) bool {
	var ok bool
	return db.QueryRow("SELECT status='denied' FROM task_authorizations WHERE provider_run_id=? AND scope=? ORDER BY id DESC LIMIT 1", run, approval.ToolScope).Scan(&ok) == nil && ok
}

// LapsedBefore is the same question for the previous executions of a request.
func LapsedBefore(db *sql.DB, job int64) bool {
	var ok bool
	return db.QueryRow("SELECT status='expired' AND expires_at<=? FROM task_authorizations WHERE job_id=? AND scope=? ORDER BY id DESC LIMIT 1", store.Now(), job, approval.ToolScope).Scan(&ok) == nil && ok
}

// RenewCheck explains why an expired approval cannot restart its request, or
// returns an empty string. Everything the panel requires still applies.
func RenewCheck(tx *sql.Tx, job Event, aid int64) (string, error) {
	const moved = "O pedido já andou ou foi encerrado."
	if !event.FromOwner(base.Parse(job.Str("event"))) {
		return "Peça de novo na conversa.", nil
	}
	if job.Str("status") != "needs_review" || job.Str("error") != CauseLapsed {
		return moved, nil
	}
	last, err := store.One(tx, "SELECT id,status,provider_run_id FROM task_authorizations WHERE job_id=? AND scope=? ORDER BY id DESC LIMIT 1", job["id"], approval.ToolScope)
	if err != nil {
		return "", err
	}
	if store.Int(last["id"]) != aid || last.Str("status") != "expired" {
		return moved, nil
	}
	// Steps of the interrupted run are covered by the renewal. Older ones are not.
	var older bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM execution_steps WHERE job_id=? AND run_id!=? AND may_mutate=1 AND status='completed' AND verified_at IS NULL)", job["id"], last["provider_run_id"]).Scan(&older); err != nil {
		return "", err
	}
	if older {
		return "Há etapas anteriores para conferir em Detalhes no painel.", nil
	}
	return Check(tx, job, false)
}

// RenewBlocks is the message with the button that renews.
func RenewBlocks(text string, aid int64) []Event {
	plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
	value := strconv.FormatInt(aid, 10)
	return []Event{
		{"type": "rich_text", "elements": []Event{{"type": "rich_text_section", "elements": approval.People(text, "")}}},
		{"type": "actions", "block_id": "approval_" + value, "elements": []Event{{"type": "button", "action_id": "approval_renew", "text": plain("Renovar pedido"), "value": value, "style": "primary"}}},
	}
}

// LapsedText keeps the lines that identify the request and drops the action.
func LapsedText(head, notice string) string {
	summary, _, _ := strings.Cut(notice, "\n\n")
	lines := strings.Split(summary, "\n")
	if len(lines) > 4 {
		lines = lines[:4]
	}
	return head + "\n" + Cut(strings.Join(lines, "\n"), 900)
}

// Cut shortens a text and shows that it did.
func Cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// RenewClick puts the request back in the queue. It grants nothing: the
// pending action asks for approval again.
func RenewClick(ctx context.Context, db *sql.DB, p Event) Event {
	a, user := approval.Click(p)
	channel, ts := base.Map(p["channel"]).Str("id"), base.Map(p["container"]).Str("message_ts")
	if a == nil || db == nil || user != event.Owner || !event.OwnerHome(channel) || a.Str("action_id") != "approval_renew" {
		return nil
	}
	v := a.Str("value")
	aid, err := strconv.ParseInt(v, 10, 64)
	if err != nil || aid <= 0 || strconv.FormatInt(aid, 10) != v || a.Str("block_id") != "approval_"+v {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	var id, run int64
	if tx.QueryRowContext(ctx, `SELECT a.job_id,a.provider_run_id FROM task_authorizations a JOIN jobs n
 ON n.event_key='notice:approval:'||a.id AND n.kind='system_notice' AND n.status='done'
 WHERE a.id=? AND a.scope=? AND a.status='expired'
 AND json_extract(n.event,'$.delivery_ts')=? AND json_extract(n.event,'$.approval_job')=a.job_id
 AND json_extract(n.event,'$.channel')=?`, aid, approval.ToolScope, ts, channel).Scan(&id, &run) != nil {
		return nil
	}
	job, err := store.One(tx, "SELECT * FROM jobs WHERE id=?", id)
	if err != nil {
		return nil
	}
	reply := func(text string) Event {
		return Event{"channel": channel, "ts": ts, "text": fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", text, id, aid), "blocks": []Event{}}
	}
	why, err := RenewCheck(tx, job, aid)
	if err != nil {
		return nil
	}
	if why != "" {
		return reply("Não dá para renovar por aqui. " + why)
	}
	note := fmt.Sprintf("Renovação da aprovação #%d pelo proprietário no Slack. A etapa terminou antes do vencimento e o resultado está na sessão.", aid)
	now := store.Now()
	if store.Exec(tx, "INSERT OR REPLACE INTO history_acceptance VALUES(?,?)", id, now) != nil ||
		store.Exec(tx, "UPDATE execution_steps SET verified_at=?,verified_note=? WHERE job_id=? AND run_id=? AND may_mutate=1 AND status='completed' AND verified_at IS NULL", now, note, id, run) != nil ||
		Enqueue(tx, job, 0, "resume") != nil ||
		store.Exec(tx, "INSERT INTO review_audit(job_id,at,action,notes) VALUES(?,?,'renew',?)", id, now, note) != nil ||
		approval.Audit(tx, id, aid, "renew", "slack") != nil || tx.Commit() != nil {
		return nil
	}
	return reply("🔄 Pedido renovado. Se a ação ainda for necessária, a aprovação chega em uma nova mensagem")
}
