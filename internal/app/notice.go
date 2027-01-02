package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// waiting tells the original thread that a decision is pending.
func (r Runtime) waiting(ctx context.Context, e Event, job int64, n *narrator, ask func() bool) bool {
	where := "na DM"
	place, _ := event.ApprovalPlace(e)
	if place == e.Str("channel") {
		where = "aqui"
	} else if place != event.BotDM {
		where = "no canal de trabalho"
	}
	if event.FromOwner(e) {
		n.wait("aguardando tua aprovação " + where + "…")
	} else {
		n.wait("aguardando aprovação…")
	}
	defer n.wait("")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if where != "aqui" && event.FromOwner(e) {
		go r.point(ctx, (slack.Client{Root: r.Root}).Do, e, job, store.Now())
	}
	return ask()
}

// follow answers the pending approval when the owner releases the conversation
// by message instead of by button.
func (r Runtime) follow(ctx context.Context, j Job, run int64, released func() bool) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if gate.TalkUntil(r.DB, j.Conversation) == 0 || !released() {
			continue
		}
		_ = store.Tx(r.DB, func(tx *sql.Tx) error {
			var aid int64
			if err := tx.QueryRow("SELECT id FROM task_authorizations WHERE job_id=? AND provider_run_id=? AND scope=? AND status='pending'", j.ID, run, approval.ToolScope).Scan(&aid); err != nil {
				return err
			}
			_, err := decideGrant(tx, j.ID, aid, "grant", approval.TalkSource, "")
			return err
		})
	}
}

// point leaves, in a thread other people can read, a note only the owner sees
// with the link to the approval.
func (r Runtime) point(ctx context.Context, api slack.Request, e Event, job int64, since float64) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for range 60 {
		var ch, ts string
		if r.DB.QueryRow(`SELECT json_extract(event,'$.channel'),json_extract(event,'$.delivery_ts') FROM jobs
 WHERE event_key LIKE 'notice:approval:%' AND json_extract(event,'$.approval_job')=? AND status='done' AND created>=? AND json_extract(event,'$.approver') IS NULL AND json_extract(event,'$.delivery_ts') IS NOT NULL ORDER BY id DESC LIMIT 1`, job, since).Scan(&ch, &ts) == nil {
			link, err := api(ctx, "bot_token", "chat.getPermalink", Event{"channel": ch, "message_ts": ts})
			if err == nil && link.Str("permalink") != "" {
				_, _ = api(ctx, "bot_token", "chat.postEphemeral", Event{"channel": e.Str("channel"), "thread_ts": event.Thread(e), "user": event.Owner, "text": "Preciso da tua aprovação para continuar: <" + link.Str("permalink") + "|abrir o pedido>"})
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// settle tidies the thread after a decision, however it was made: a run grant
// stays in the audit trail. Only refusal and conversation warnings stay in Slack.
func (r Runtime) settle(ctx context.Context, api slack.Request) error {
	var notice, aid, job, tries int64
	var raw, status, source string
	err := r.DB.QueryRow(`SELECT n.id,n.event,a.id,a.job_id,a.status,a.source,coalesce(json_extract(n.event,'$._settle_tries'),0) FROM task_authorizations a
 JOIN jobs n ON n.event_key='notice:approval:'||a.id AND n.kind='system_notice' AND n.status='done'
 WHERE a.scope=? AND a.status IN ('granted','consumed','denied','revoked') AND a.created>? AND json_extract(n.event,'$.delivery_ts') IS NOT NULL
 AND json_extract(n.event,'$._tidy')=1 AND coalesce(json_extract(n.event,'$._settle_after'),0)<=?
 ORDER BY a.id LIMIT 1`, approval.ToolScope, store.Now()-86400, store.Now()).Scan(&notice, &raw, &aid, &job, &status, &source, &tries)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	e := base.Parse(raw)
	method, update := settled(e.Str("channel"), e.Str("delivery_ts"), status, source, job, aid)
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err = api(call, "bot_token", method, update)
	if ctx.Err() != nil {
		return nil
	}
	if slack.Unanswered(err) {
		_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._settle_after',?) WHERE id=?", store.Now()+slack.Retry(err), notice)
		return err
	}
	var problem *slack.Problem
	gone := errors.As(err, &problem) && problem.Code == "message_not_found"
	if err == nil || gone || tries+1 >= lapseTries {
		_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._tidy',0) WHERE id=?", notice)
		return err
	}
	_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._settle_tries',?,'$._settle_after',?) WHERE id=?", tries+1, store.Now()+float64(tries+1)*30, notice)
	return err
}

func settled(channel, ts, status, source string, job, aid int64) (string, Event) {
	text := ""
	switch {
	case status == "denied":
		text = "Ação bloqueada"
	case status != "revoked" && source == approval.TalkSource:
		text = "Conversa liberada. Para parar, envie liberar encerrar nesta thread"
	default:
		return "chat.delete", Event{"channel": channel, "ts": ts}
	}
	return "chat.update", Event{"channel": channel, "ts": ts, "text": fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", text, job, aid), "blocks": []Event{}}
}
