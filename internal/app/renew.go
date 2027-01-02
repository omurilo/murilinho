package app

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/review"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// lapseTries is how many times Slack may refuse a change before it is left.
const lapseTries = 5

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
		why, err = review.RenewCheck(tx, row, aid)
		return err
	}); err != nil {
		return err
	}
	e := base.Parse(raw)
	update := Event{"channel": e.Str("channel"), "ts": e.Str("delivery_ts")}
	if why == "" {
		update["text"] = fmt.Sprintf("%s Pedido #%d · Aprovação #%d", review.RenewNotice, job, aid)
		update["blocks"] = review.RenewBlocks(review.LapsedText(review.RenewNotice, body), aid)
	} else {
		text := review.LapsedText(review.ClosedNotice, body) + "\n" + why
		update["text"] = fmt.Sprintf("%s Pedido #%d · Aprovação #%d", review.ClosedNotice, job, aid)
		update["blocks"] = review.RenewBlocks(text, aid)[:1]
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
			if err := queueReview(tx, Job{ID: job, Events: []Event{origin}}, review.CauseLapsed); err != nil {
				return err
			}
		}
		return store.Exec(tx, "UPDATE jobs SET event=json_set(event,'$._lapsed',1) WHERE id=?", notice)
	})
}

func approvalClick(ctx context.Context, db *sql.DB, p Event) Event {
	if update := review.RenewClick(ctx, db, p); update != nil {
		return update
	}
	if update := review.ContinueClick(ctx, db, p); update != nil {
		return update
	}
	return nativeClick(ctx, db, p)
}
