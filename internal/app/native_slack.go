package app

import (
	"context"
	"database/sql"
	"strconv"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/review"
	"murilinho/internal/store"
)

func nativeClick(ctx context.Context, db *sql.DB, p Event) Event {
	a, user := approval.Click(p)
	if a == nil || db == nil || user == event.Owner && !event.OwnerHome(base.Map(p["channel"]).Str("id")) {
		return nil
	}
	ts := base.Map(p["container"]).Str("message_ts")
	action := map[string]string{"approval_grant": "grant", "approval_run": "grant", "approval_talk": "grant", "approval_deny": "deny"}[a.Str("action_id")]
	v := a.Str("value")
	aid, err := strconv.ParseInt(v, 10, 64)
	if err != nil || aid <= 0 || strconv.FormatInt(aid, 10) != v || action == "" || a.Str("block_id") != "approval_"+v {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	var job, run int64
	err = tx.QueryRowContext(ctx, `SELECT a.job_id,a.provider_run_id FROM task_authorizations a JOIN jobs n
 ON n.event_key='notice:approval:'||a.id AND n.kind='system_notice' AND n.status='done'
 WHERE a.id=? AND a.scope=? AND a.status='pending' AND a.expires_at>?
 AND json_extract(n.event,'$.delivery_ts')=? AND json_extract(n.event,'$.approval_job')=a.job_id
 AND json_extract(n.event,'$.channel')=?
 AND a.actor=?6 AND coalesce(json_extract(n.event,'$.approver'),?7)=?6`, aid, approval.ToolScope, store.Now(), ts, base.Map(p["channel"]).Str("id"), user, event.Owner).Scan(&job, &run)
	if err != nil || !approval.Active(tx, job, run) {
		return nil
	}
	source := "slack"
	if a.Str("action_id") == "approval_run" {
		if user != event.Owner {
			return nil
		}
		source = approval.RunSource
	}
	if a.Str("action_id") == "approval_talk" {
		var key string
		var raw string
		if user != event.Owner || tx.QueryRow("SELECT coalesce(conversation,''),event FROM jobs WHERE id=?", job).Scan(&key, &raw) != nil || key == "" || !event.FromOwner(base.Parse(raw)) {
			return nil
		}
		var held string
		if tx.QueryRow("SELECT coalesce(json_extract(event,'$.approval_held'),'') FROM jobs WHERE event_key='notice:approval:'||?", aid).Scan(&held) != nil || held == "fixed" {
			return nil
		}
		if held == "cluster" {
			if gate.TalkUntil(tx, key) == 0 {
				return nil
			}
			err = gate.ReleaseCluster(tx, key)
		} else {
			err = gate.ReleaseTalk(tx, key)
		}
		if err != nil {
			return nil
		}
		source = approval.TalkSource
	}
	if _, err = review.Decide(tx, user, job, aid, action, source, "button:"+v+":"+ts); err != nil || tx.Commit() != nil {
		return nil
	}
	state := map[string]string{"grant": "granted", "deny": "denied"}[action]
	_, update := settled(base.Map(p["channel"]).Str("id"), ts, state, source, job, aid)
	return update
}
