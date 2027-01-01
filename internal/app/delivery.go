package app

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"murilinho/internal/base"
)

// Same UUIDv5 URL namespace as the existing Slack sender. This is a message
// identifier, never evidence that Slack accepted an interrupted request.
func clientMessageID(key string) string {
	ns := []byte{0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	id := sha1.Sum(append(ns, []byte(key)...))
	id[6] = id[6]&15 | 80
	id[8] = id[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

type SlackPost struct {
	jobID    int64
	Channel  string  `json:"channel"`
	Thread   string  `json:"thread_ts,omitempty"`
	Text     string  `json:"text"`
	Blocks   []Event `json:"blocks"`
	ClientID string  `json:"client_msg_id"`
	Unfurl   bool    `json:"unfurl_links"`
	Plain    []Event `json:"-"` // simpler blocks, used only if Slack rejects the first ones
}
type Receipt struct {
	OK          bool
	TS          string
	RateLimited bool
	RetryAfter  time.Duration
}
type Sender func(context.Context, SlackPost) (Receipt, error)

// A network call never holds a SQLite write lock. Only an explicit rate-limit
// rejection, or a request that never left this Mac, may put the same message
// back in the outbox.
func deliverOne(ctx context.Context, db *sql.DB, send Sender, clock func() time.Time) (sent bool, err error) {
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
	var event Event
	if json.Unmarshal(raw, &event) != nil || event.Str("channel") == "" || event.Str("ts") == "" || body == "" {
		if err = quarantine(tx, id, causeDelivery); err != nil {
			return false, err
		}
		if event.Str("channel") != "" && event.Str("kind") != "system_notice" {
			if err = queueReview(tx, Job{ID: id, Events: []Event{event}}, causeDelivery); err != nil {
				return false, err
			}
		}
		return false, tx.Commit()
	}
	channel, thread := eventDestination(event)
	configNotice := strings.HasPrefix(key, "notice:config:")
	if configNotice {
		aid := panelNum(event["config_authorization"])
		var pending bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM task_authorizations WHERE id=? AND scope=? AND status='pending' AND expires_at>?)", aid, appScope, clock().Unix()).Scan(&pending); err != nil {
			return false, err
		}
		if !pending || event.Str("kind") != "system_notice" || event.Str("channel") != botDM || key != fmt.Sprintf("notice:config:%d", aid) {
			if _, err = tx.Exec("UPDATE jobs SET status='ignored',error='authorization:inactive',updated=? WHERE id=?", clock().Unix(), id); err != nil {
				return false, err
			}
			return false, tx.Commit()
		}
	}
	private := event.Str("kind") == "request" && (strings.HasPrefix(channel, "D") || event.Has("_personal_dm")) && channel != botDM
	if private {
		channel, thread = botDM, ""
		err = tx.QueryRow("SELECT thread_ts FROM thread_routes WHERE conversation=?", eventConversation(event)).Scan(&thread)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
	}
	if chars := []rune(body); len(chars) > 11900 {
		body = string(chars[:11900])
	}
	post := SlackPost{jobID: id, Channel: channel, Thread: thread, Text: body, ClientID: clientMessageID(key), Blocks: []Event{{"type": "markdown", "text": body}}}
	if configNotice {
		post.Blocks = nil
		for _, line := range strings.Split(body, "\n\n") {
			post.Blocks = append(post.Blocks, Event{"type": "section", "text": Event{"type": "plain_text", "text": line}})
		}
	}
	if aid := panelNum(event["approval_id"]); aid > 0 && key == fmt.Sprintf("notice:approval:%d", aid) && event.Str("kind") == "system_notice" && (ownerHome(channel) || event.Has("approver")) {
		post.Blocks = approvalBlocks(body, event.Str("approval_target"), aid, !event.Has("approver"), !event.Has("approval_guest"))
		if held := event.Str("approval_held"); held != "" {
			heldButtons(post.Blocks, held)
		}
		if view := base.Map(event["approval_view"]); view.Str("title") != "" {
			post.Plain = post.Blocks
			rest := post.Blocks[1:]
			if view.Str("to") != "" {
				// The view already names the person, so only the buttons follow.
				rest = rest[len(rest)-1:]
			}
			post.Blocks = append([]Event{viewBlock(view)}, rest...)
		}
	}
	if view := base.Map(event["alert_view"]); view.Str("title") != "" && event.Str("kind") == "system_notice" {
		post.Blocks = []Event{viewBlock(view)}
		post.Plain = []Event{{"type": "section", "text": Event{"type": "plain_text", "text": body}}}
	}
	menuPost := false
	if event.Has("_menu_click") {
		post.Text = "*" + event.Str("text") + "*\n" + body
		post.Blocks = []Event{{"type": "markdown", "text": post.Text}}
	}
	if items := base.Items(event["_models"]); len(items) > 0 && ownerHome(channel) && slackOwnerRequest(event) {
		menuPost = true
		post.Text = body
		post.Blocks = modelBlocks(id, body, items)
	}
	if cmd, _ := matchCommand(strings.ToLower(strings.TrimSpace(prefix.ReplaceAllString(strings.TrimSpace(event.Str("text")), "")))); cmd == "help" && slackOwnerRequest(event) {
		if menu, blocks := commandMenu(id); menu == body && ownerHome(channel) && event.Str("channel") == channel {
			menuPost = true
			post.Blocks = blocks
		}
	}
	if !menuPost && channel == botDM && event.Str("channel") == botDM && slackOwnerRequest(event) && state == "ready" {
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
	var refused *slackProblem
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
		if menuPost || (event.Str("kind") == "system_notice" && event.Has("approval_id")) {
			_, err = finish.Exec("UPDATE jobs SET event=json_set(event, '$.delivery_ts', ?) WHERE id=?", receipt.TS, id)
		}
		if private {
			_, err = finish.Exec("INSERT OR IGNORE INTO thread_routes(conversation,thread_ts) VALUES(?,?)", eventConversation(event), receipt.TS)
		}
	case errors.Is(sendErr, errSlackOffline):
		next = state
		cause = nil
		_, err = finish.Exec("INSERT OR REPLACE INTO config(key,value) VALUES('delivery_after',?)", float64(now.UnixNano())/1e9+slackRetry(sendErr))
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
		if err = queueCritique(finish, id, event, receipt.TS, float64(now.Unix())); err != nil {
			return true, err
		}
	}
	return true, finish.Commit()
}
