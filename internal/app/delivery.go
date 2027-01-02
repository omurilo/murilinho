package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/models"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// A network call never holds a SQLite write lock. Only an explicit rate-limit
// rejection, or a request that never left this Mac, may put the same message
// back in the outbox.
func deliverOne(ctx context.Context, db *sql.DB, send slack.Sender, clock func() time.Time) (sent bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var id int64
	var key, state, body string
	var raw []byte
	defer func() {
		if p := recover(); p != nil {
			// The same record would fail again at every round.
			_ = tx.Rollback()
			if id == 0 {
				panic(p)
			}
			sent, err = false, quarantine(db, id, causeDelivery)
		}
	}()
	err = tx.QueryRow(`SELECT id,event_key,status,coalesce(event,''),coalesce(response,'') FROM jobs
 WHERE status IN ('ready','error_ready') AND coalesce((SELECT cast(value AS REAL) FROM config WHERE key='delivery_after'),0)<=?
 ORDER BY id LIMIT 1`, clock().Unix()).Scan(&id, &key, &state, &raw, &body)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var entry Event
	if json.Unmarshal(raw, &entry) != nil || entry.Str("channel") == "" || entry.Str("ts") == "" || body == "" {
		if err = quarantine(tx, id, causeDelivery); err != nil {
			return false, err
		}
		if entry.Str("channel") != "" && entry.Str("kind") != "system_notice" {
			if err = queueReview(tx, Job{ID: id, Events: []Event{entry}}, causeDelivery); err != nil {
				return false, err
			}
		}
		return false, tx.Commit()
	}
	channel, thread := event.Destination(entry)
	configNotice := strings.HasPrefix(key, "notice:config:")
	if configNotice {
		aid := store.Int(entry["config_authorization"])
		var pending bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM task_authorizations WHERE id=? AND scope=? AND status='pending' AND expires_at>?)", aid, approval.ConfigScope, clock().Unix()).Scan(&pending); err != nil {
			return false, err
		}
		if !pending || entry.Str("kind") != "system_notice" || entry.Str("channel") != event.BotDM || key != fmt.Sprintf("notice:config:%d", aid) {
			if _, err = tx.Exec("UPDATE jobs SET status='ignored',error='authorization:inactive',updated=? WHERE id=?", clock().Unix(), id); err != nil {
				return false, err
			}
			return false, tx.Commit()
		}
	}
	private := entry.Str("kind") == "request" && (strings.HasPrefix(channel, "D") || entry.Has("_personal_dm")) && channel != event.BotDM
	if private {
		channel, thread = event.BotDM, ""
		err = tx.QueryRow("SELECT thread_ts FROM thread_routes WHERE conversation=?", event.Conversation(entry)).Scan(&thread)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
	}
	if chars := []rune(body); len(chars) > 11900 {
		body = string(chars[:11900])
	}
	post := slack.Post{Job: id, Channel: channel, Thread: thread, Text: body, ClientID: slack.MessageID(key), Blocks: []Event{{"type": "markdown", "text": body}}}
	if configNotice {
		post.Blocks = nil
		for _, line := range strings.Split(body, "\n\n") {
			post.Blocks = append(post.Blocks, Event{"type": "section", "text": Event{"type": "plain_text", "text": line}})
		}
	}
	if aid := store.Int(entry["approval_id"]); aid > 0 && key == fmt.Sprintf("notice:approval:%d", aid) && entry.Str("kind") == "system_notice" && (event.OwnerHome(channel) || entry.Has("approver")) {
		post.Blocks = approval.Buttons(body, entry.Str("approval_target"), aid, !entry.Has("approver"), !entry.Has("approval_guest"))
		if held := entry.Str("approval_held"); held != "" {
			approval.HeldButtons(post.Blocks, held)
		}
		if view := base.Map(entry["approval_view"]); view.Str("title") != "" {
			post.Plain = post.Blocks
			rest := post.Blocks[1:]
			if view.Str("to") != "" {
				// The view already names the person, so only the buttons follow.
				rest = rest[len(rest)-1:]
			}
			post.Blocks = append([]Event{approval.Block(view)}, rest...)
		}
	}
	if view := base.Map(entry["alert_view"]); view.Str("title") != "" && entry.Str("kind") == "system_notice" {
		post.Blocks = []Event{approval.Block(view)}
		post.Plain = []Event{{"type": "section", "text": Event{"type": "plain_text", "text": body}}}
	}
	menuPost := false
	if entry.Has("_menu_click") {
		post.Text = "*" + entry.Str("text") + "*\n" + body
		post.Blocks = []Event{{"type": "markdown", "text": post.Text}}
	}
	if items := base.Items(entry["_models"]); len(items) > 0 && event.OwnerHome(channel) && event.FromOwner(entry) {
		menuPost = true
		post.Text = body
		post.Blocks = models.Blocks(id, body, items)
	}
	if cmd, _ := matchCommand(strings.ToLower(strings.TrimSpace(event.LeadingMention.ReplaceAllString(strings.TrimSpace(entry.Str("text")), "")))); cmd == "help" && event.FromOwner(entry) {
		if menu, blocks := commandMenu(id); menu == body && event.OwnerHome(channel) && entry.Str("channel") == channel {
			menuPost = true
			post.Blocks = blocks
		}
	}
	if !menuPost && channel == event.BotDM && entry.Str("channel") == event.BotDM && event.FromOwner(entry) && state == "ready" {
		var ran bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM job_runs WHERE job_id=?)", id).Scan(&ran); err != nil {
			return false, err
		}
		if ran {
			menuPost = true
			post.Plain = post.Blocks
			post.Blocks = append(post.Blocks, followupBlocks(id)...)
		}
	}
	res, err := tx.Exec("UPDATE jobs SET status='sending',updated=? WHERE id=? AND status=?", clock().Unix(), id, state)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, fmt.Errorf("reserva de entrega perdida #%d", id)
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	receipt, sendErr := send(ctx, post)
	// Finish recording even when cancellation arrived during the request.
	finish, err := db.Begin()
	if err != nil {
		return true, err
	}
	defer finish.Rollback()
	now := clock()
	next := "delivery_uncertain"
	var cause any = "slack:unconfirmed"
	var refused *slack.Problem
	if errors.As(sendErr, &refused) {
		cause = "slack:" + refused.Code
	}
	switch {
	case sendErr == nil && receipt.OK && !receipt.RateLimited && receipt.TS != "":
		next = "done"
		if state == "error_ready" {
			next = "failed"
		}
		cause = nil
		if menuPost || (entry.Str("kind") == "system_notice" && entry.Has("approval_id")) {
			_, err = finish.Exec("UPDATE jobs SET event=json_set(event, '$.delivery_ts', ?) WHERE id=?", receipt.TS, id)
		}
		if private {
			_, err = finish.Exec("INSERT OR IGNORE INTO thread_routes(conversation,thread_ts) VALUES(?,?)", event.Conversation(entry), receipt.TS)
		}
	case errors.Is(sendErr, slack.ErrOffline):
		next = state
		cause = nil
		_, err = finish.Exec("INSERT OR REPLACE INTO config(key,value) VALUES('delivery_after',?)", float64(now.UnixNano())/1e9+slack.Retry(sendErr))
	case sendErr == nil && !receipt.OK && receipt.RateLimited:
		delay := receipt.RetryAfter
		if delay <= 0 {
			delay = 30 * time.Second
		}
		next = state
		cause = "slack:ratelimited"
		_, err = finish.Exec("INSERT OR REPLACE INTO config(key,value) VALUES('delivery_after',?)", float64(now.Add(delay).UnixNano())/1e9)
	}
	if err != nil {
		return true, err
	}
	res, err = finish.Exec("UPDATE jobs SET status=?,error=coalesce(?,error),updated=? WHERE id=? AND status='sending'", next, cause, now.Unix(), id)
	if err != nil {
		return true, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return true, fmt.Errorf("estado da entrega mudou #%d", id)
	}
	if next == "done" {
		if err = queueCritique(finish, id, entry, receipt.TS, float64(now.Unix())); err != nil {
			return true, err
		}
	}
	return true, finish.Commit()
}
