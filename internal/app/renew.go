package app

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// An approval nobody answered is not a refusal. The request stops with its own
// cause, the Slack message loses the dead buttons and offers a renewal.
const (
	causeLapsed  = "approval:expired"
	lapsedReply  = "A aprovação venceu sem resposta do proprietário. Ele não negou a ação. Nada foi executado. Não tente por outro caminho. O pedido para aqui e continua quando ele renovar."
	renewPrompt  = "\nAPROVACAO_VENCIDA. A última aprovação deste pedido venceu sem resposta. O proprietário não negou a ação e retomou o pedido. Se ela ainda for necessária, solicite de novo a mesma ação pela ferramenta normal, e o controlador pede a aprovação outra vez. Isto não autoriza a ação."
	renewNotice  = "⏰ Este pedido de aprovação venceu sem resposta. A ação não foi executada."
	closedNotice = "⏰ Este pedido de aprovação não vale mais. A ação não foi executada."
	lapseTries   = 5
)

// approvalLapsed reports whether the last tool approval of a run ran out of time.
func approvalLapsed(db *sql.DB, run int64) bool {
	var ok bool
	return db.QueryRow("SELECT status='expired' AND expires_at<=? FROM task_authorizations WHERE provider_run_id=? AND scope=? ORDER BY id DESC LIMIT 1", store.Now(), run, approval.ToolScope).Scan(&ok) == nil && ok
}

// lapsedBefore is the same question for the previous executions of a request.
func lapsedBefore(db *sql.DB, job int64) bool {
	var ok bool
	return db.QueryRow("SELECT status='expired' AND expires_at<=? FROM task_authorizations WHERE job_id=? AND scope=? ORDER BY id DESC LIMIT 1", store.Now(), job, approval.ToolScope).Scan(&ok) == nil && ok
}

// renewCheck explains why an expired approval cannot restart its request, or
// returns an empty string. Everything the panel requires still applies.
func renewCheck(tx *sql.Tx, job Event, aid int64) (string, error) {
	const moved = "O pedido já andou ou foi encerrado."
	if !event.FromOwner(base.Parse(job.Str("event"))) {
		return "Peça de novo na conversa.", nil
	}
	if job.Str("status") != "needs_review" || job.Str("error") != causeLapsed {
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
	return resumeChecks(tx, job, false)
}

func renewBlocks(text string, aid int64) []Event {
	plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
	value := strconv.FormatInt(aid, 10)
	return []Event{
		{"type": "rich_text", "elements": []Event{{"type": "rich_text_section", "elements": approval.People(text, "")}}},
		{"type": "actions", "block_id": "approval_" + value, "elements": []Event{{"type": "button", "action_id": "approval_renew", "text": plain("Renovar pedido"), "value": value, "style": "primary"}}},
	}
}

// lapsedText keeps the lines that identify the request and drops the action.
func lapsedText(head, notice string) string {
	summary, _, _ := strings.Cut(notice, "\n\n")
	lines := strings.Split(summary, "\n")
	if len(lines) > 4 {
		lines = lines[:4]
	}
	return head + "\n" + noticeCut(strings.Join(lines, "\n"), 900)
}
func noticeCut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// lapse replaces one expired approval message at a time. It waits for the run
// to finish, because only then is it known whether the request can continue.
func (r Runtime) lapse(ctx context.Context, api slack.Request) error {
	var notice, aid, job int64
	var raw, body string
	err := r.DB.QueryRow(`SELECT n.id,n.event,n.response,a.id,a.job_id FROM task_authorizations a
 JOIN jobs n ON n.event_key='notice:approval:'||a.id AND n.kind='system_notice' AND n.status='done'
 JOIN job_runs x ON x.id=a.provider_run_id AND x.finished IS NOT NULL
 WHERE a.scope=? AND a.status='expired' AND a.expires_at>? AND json_extract(n.event,'$.delivery_ts') IS NOT NULL
 AND json_extract(n.event,'$._lapsed') IS NULL AND coalesce(json_extract(n.event,'$._lapse_after'),0)<=?
 ORDER BY a.id LIMIT 1`, approval.ToolScope, store.Now()-86400, store.Now()).Scan(&notice, &raw, &body, &aid, &job)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	var why string
	var origin Event
	if err = store.Tx(r.DB, func(tx *sql.Tx) error {
		row, err := store.One(tx, "SELECT * FROM jobs WHERE id=?", job)
		if err != nil {
			return err
		}
		origin = base.Parse(row.Str("event"))
		why, err = renewCheck(tx, row, aid)
		return err
	}); err != nil {
		return err
	}
	e := base.Parse(raw)
	update := Event{"channel": e.Str("channel"), "ts": e.Str("delivery_ts")}
	if why == "" {
		update["text"] = fmt.Sprintf("%s Pedido #%d · Aprovação #%d", renewNotice, job, aid)
		update["blocks"] = renewBlocks(lapsedText(renewNotice, body), aid)
	} else {
		text := lapsedText(closedNotice, body) + "\n" + why
		update["text"] = fmt.Sprintf("%s Pedido #%d · Aprovação #%d", closedNotice, job, aid)
		update["blocks"] = renewBlocks(text, aid)[:1]
	}
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err = api(call, "bot_token", "chat.update", update); err == nil {
		_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._lapsed',1) WHERE id=?", notice)
		if why == "" && r.Root != "" {
			r.mark(ctx, slack.Client{Root: r.Root}, origin, true)
		}
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	// Repeating the same change is harmless, so only an answer from Slack counts
	// as a try. With the Mac asleep or offline it waits for the connection.
	if slack.Unanswered(err) {
		_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._lapse_after',?) WHERE id=?", store.Now()+slack.Retry(err), notice)
		return err
	}
	tries := store.Int(e["_lapse_tries"]) + 1
	if tries < lapseTries {
		_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._lapse_tries',?,'$._lapse_after',?) WHERE id=?", tries, store.Now()+float64(tries*30), notice)
		return err
	}
	// The message could not be changed: fall back to the usual review notice.
	return store.Tx(r.DB, func(tx *sql.Tx) error {
		if why == "" {
			if err := queueReview(tx, Job{ID: job, Events: []Event{origin}}, causeLapsed); err != nil {
				return err
			}
		}
		return store.Exec(tx, "UPDATE jobs SET event=json_set(event,'$._lapsed',1) WHERE id=?", notice)
	})
}

// renewClick puts the request back in the queue. It grants nothing: the
// pending action asks for approval again.
func renewClick(ctx context.Context, db *sql.DB, p Event) Event {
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
	why, err := renewCheck(tx, job, aid)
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
		enqueueReview(tx, job, 0, "resume") != nil ||
		store.Exec(tx, "INSERT INTO review_audit(job_id,at,action,notes) VALUES(?,?,'renew',?)", id, now, note) != nil ||
		approval.Audit(tx, id, aid, "renew", "slack") != nil || tx.Commit() != nil {
		return nil
	}
	return reply("🔄 Pedido renovado. Se a ação ainda for necessária, a aprovação chega em uma nova mensagem")
}

func approvalClick(ctx context.Context, db *sql.DB, p Event) Event {
	if update := renewClick(ctx, db, p); update != nil {
		return update
	}
	if update := continueClick(ctx, db, p); update != nil {
		return update
	}
	return nativeClick(ctx, db, p)
}
