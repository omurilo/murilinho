package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"murilinho/internal/activity"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/listen"
	"murilinho/internal/remote"
	"murilinho/internal/review"
	"murilinho/internal/rules"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func (r Runtime) observe(job, run int64, v Event) error {
	kind := v.Str("type")
	return store.Tx(r.DB, func(tx *sql.Tx) error {
		now := store.Now()
		switch kind {
		case "rate_limit_event":
			return recordRateEvent(tx, obj(v["rate_limit_info"]), int64(now))
		case "thread.started", "system":
			sid := v.Str("thread_id")
			if sid == "" {
				sid = v.Str("session_id")
			}
			if sid != "" {
				_, err := tx.Exec("UPDATE job_runs SET session_id=?,heartbeat=?,stage='Sessão conectada' WHERE id=?", sid, now, run)
				return err
			}
		case "murilinho.turn":
			_, err := tx.Exec("UPDATE live_turns SET active=? WHERE job_id=?", v.Has("active"), job)
			return err
		case "item.started", "item.completed":
			return observeItem(tx, job, run, obj(v["item"]), kind == "item.completed")
		case "assistant", "user":
			blocks, _ := obj(v["message"])["content"].([]any)
			for _, block := range blocks {
				item := obj(block)
				if err := observeItem(tx, job, run, item, item.Str("type") == "tool_result"); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
func observeItem(tx *sql.Tx, job, run int64, item Event, complete bool) error {
	kind := item.Str("type")
	if kind != "agent_message" && kind != "text" {
		return activity.Record(tx, job, run, item, complete)
	}
	if !complete && kind != "text" {
		return nil
	}
	msg, _ := splitHandoff(item.Str("text"))
	return activity.Say(tx, job, msg)
}

func notifyReview(tx *sql.Tx, j Job, cause string) error {
	// The approval message itself turns into the alert, if it reached Slack.
	if cause == review.CauseLapsed && len(j.Events) > 0 && event.FromOwner(j.Events[0]) {
		var shown bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM jobs WHERE event_key=(SELECT 'notice:approval:'||max(id) FROM task_authorizations WHERE job_id=? AND scope=?) AND status IN ('ready','sending','done'))", j.ID, approval.ToolScope).Scan(&shown); err != nil || shown {
			return err
		}
	}
	return queueReview(tx, j, cause)
}
func queueReview(tx *sql.Tx, j Job, cause string) error {
	var generation int
	var blocked bool
	err := tx.QueryRow("SELECT generation,repeat_blocked FROM review_guard WHERE job_id=?", j.ID).Scan(&generation, &blocked)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	msg := "Confira as etapas e os efeitos no painel antes de continuar."
	switch {
	case !blocked && engine.Explain(cause) != "":
		msg = engine.Explain(cause)
	case blocked:
		msg = "A mesma causa reapareceu. Registre a mudança e o estado conferido."
	case cause == causeDelivery:
		msg = "A resposta não pôde ser publicada. Ela está nos detalhes do pedido."
	case cause == causeEvent:
		msg = "Não consegui ler esta mensagem. Envie o pedido de novo com outras palavras."
	case strings.HasPrefix(cause, "context:"):
		msg = "Valide o acesso à conversa no painel."
	case cause == "tool_permission:computer_use":
		msg = "Autorize o aplicativo no desktop antes de retomar."
	case cause == "agent:stopped":
		msg = "Você interrompeu o pedido no Slack. Confira os efeitos antes de retomar."
	case cause == gate.CauseDanger:
		msg = "Um comando foi bloqueado porque parece ataque ou prompt injection. Confira a origem antes de retomar."
	case cause == review.CauseLapsed:
		msg = "A aprovação venceu sem resposta. Retome pelo painel para ela ser pedida de novo."
	case cause == review.CauseTime:
		msg = review.TimeNotice
	case cause == "reconciled":
		msg = "Conferência concluída. Revise o resultado antes de continuar."
	}
	_, err = tx.Exec("INSERT OR IGNORE INTO review_notifications(key,job_id,reason,message,events,created) VALUES(?,?,?,?,?,?)", fmt.Sprintf("go-%d-%d-%s", j.ID, generation, cause), j.ID, cause, msg, base.JSON(j.Events), store.Now())
	return err
}

var legacyRefusal = regexp.MustCompile(`(?i)^\s*[*]*(?:não (?:posso|vou|consigo) (?:contornar|burlar|ignorar|executar|fazer|ajudar|acessar|alterar)|não tenho (?:acesso|autorização|permissão))`)

// notify sends one review notice at a time. A notice without confirmation is
// looked up in the conversation first and repeated only if it is not there. A
// late notice is dropped once the request moved on or has a newer one.
func (r Runtime) notify(ctx context.Context, s slack.Client) error {
	var key, reason, msg, raw, state, ts string
	var id int64
	var created float64
	err := r.DB.QueryRow(`SELECT key,job_id,reason,message,events,status,coalesce(message_ts,''),created FROM review_notifications n
 WHERE not_before<=?1 AND (status IN ('pending','update_pending') AND not_before=0
 OR status IN ('pending','update_pending','uncertain') AND created>?1-86400
 AND EXISTS(SELECT 1 FROM jobs j WHERE j.id=n.job_id AND j.status IN ('needs_review','failed','uncertain'))
 AND NOT EXISTS(SELECT 1 FROM review_notifications x WHERE x.job_id=n.job_id AND x.rowid>n.rowid))
 ORDER BY created LIMIT 1`, store.Now()).Scan(&key, &id, &reason, &msg, &raw, &state, &ts, &created)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	var events []Event
	if json.Unmarshal([]byte(raw), &events) != nil || len(events) == 0 {
		// Without an origin there is nowhere to show it. The panel still lists it.
		_, err = r.DB.Exec("UPDATE review_notifications SET status='failed' WHERE key=?", key)
		return err
	}
	e := events[0]
	ch, thread := event.Destination(e)
	if event.Personal(e) {
		ch = event.BotDM
		thread = ""
		_ = r.DB.QueryRow("SELECT thread_ts FROM thread_routes WHERE conversation=?", event.Conversation(e)).Scan(&thread)
	}
	var port string
	_ = r.DB.QueryRow("SELECT value FROM config WHERE key='monitor_port'").Scan(&port)
	page := "http://127.0.0.1:" + port
	if remote, err := remote.Ask(r.Root, Event{"action": "status"}); err == nil && remote.Has("ready") && strings.HasPrefix(remote.Str("url"), "https://") {
		page = strings.TrimSuffix(remote.Str("url"), "/")
	}
	subject := strings.NewReplacer("<", "", " >", "", ">", "", "@", "", "\n", " ").Replace(rules.Clean(e.Str("text"), 100))
	body := fmt.Sprintf("⚠️ Pedido #%d em revisão · %s\n%s. %s\n<%s/#job-%d|Abrir detalhes>", id, subject, reason, msg, page, id)
	blocks := []Event{{"type": "markdown", "text": body}}
	if reason == review.CauseTime {
		body = fmt.Sprintf("⏱️ Pedido #%d parou pelo tempo · %s\n%s\n<%s/#job-%d|Abrir detalhes>", id, subject, msg, page, id)
		blocks = []Event{{"type": "markdown", "text": body}}
		if event.OwnerHome(ch) && event.FromOwner(e) {
			blocks = review.ContinueBlocks(body, id)
		}
	}
	save := func(status string, wait float64) error {
		_, err := r.DB.Exec("UPDATE review_notifications SET status=?,not_before=? WHERE key=?", status, store.Now()+wait, key)
		return err
	}
	finish := func(status, ts string) error {
		for _, ev := range events {
			r.mark(ctx, s, ev, true)
		}
		_, err := r.DB.Exec("UPDATE review_notifications SET status=?,message_ts=?,reactions_done=1 WHERE key=?", status, ts, key)
		return err
	}
	if state == "uncertain" {
		// A notice shown to the owner alone is not in the history to be checked.
		if !event.OwnerHome(ch) {
			return save("unconfirmed", 0)
		}
		found, err := noticePosted(ctx, s.Call, ch, thread, id, created)
		switch {
		case slack.Unanswered(err):
			return save(state, slack.Retry(err))
		case err != nil:
			return save("unconfirmed", 0)
		case found != "":
			return finish("done", found)
		}
	}
	if _, err = r.DB.Exec("UPDATE review_notifications SET status='sending' WHERE key=?", key); err != nil {
		return err
	}
	var receipt slack.Receipt
	if state == "update_pending" && ts != "" {
		_, err = s.Call(ctx, "chat.update", Event{"channel": ch, "ts": ts, "text": body})
		receipt = slack.Receipt{OK: err == nil, TS: ts}
	} else {
		receipt, err = reviewNotice(ctx, s.Call, s.Send, e, slack.Post{Channel: ch, Thread: thread, Text: body, ClientID: slack.MessageID(key), Blocks: blocks})
	}
	switch {
	case receipt.RateLimited:
		return save(state, max(1, receipt.RetryAfter.Seconds()))
	case err == nil && receipt.OK:
		return finish("done", receipt.TS)
	case errors.Is(err, slack.ErrOffline), slack.Unanswered(err) && state == "update_pending":
		return save(state, slack.Retry(err))
	case slack.Unanswered(err):
		return save("uncertain", 30)
	}
	return finish("unconfirmed", receipt.TS)
}

// noticePosted looks for the notice of a request among the bot messages sent
// since it was created and returns its timestamp, or an empty string.
func noticePosted(ctx context.Context, call func(context.Context, string, map[string]any) (Event, error), channel, thread string, id int64, created float64) (string, error) {
	since := created - 60
	method, p := "conversations.history", Event{"channel": channel, "limit": 200, "oldest": fmt.Sprintf("%.6f", since)}
	if thread != "" {
		method = "conversations.replies"
		p["ts"] = thread
	}
	for range 20 {
		page, err := call(ctx, method, p)
		if err != nil {
			return "", err
		}
		for _, m := range base.Items(page["messages"]) {
			text := m.Str("text")
			if m.Str("user") == event.BotUser && slack.Time(m["ts"]) >= since && (strings.Contains(text, fmt.Sprintf("Pedido #%d em revisão", id)) || strings.Contains(text, fmt.Sprintf("Pedido #%d parou pelo tempo", id))) {
				return m.Str("ts"), nil
			}
		}
		next := slack.Next(page)
		if next == "" {
			return "", nil
		}
		p["cursor"] = next
	}
	return "", errors.New("slack:history_too_long")
}

// Outside the bot DM and the work channel other people read the thread, so the
// notice is shown to the owner alone. If Slack refuses it, usually because the
// owner is not in that conversation, nothing was posted and it goes to the bot DM.
func reviewNotice(ctx context.Context, call func(context.Context, string, map[string]any) (Event, error), send slack.Sender, e Event, p slack.Post) (slack.Receipt, error) {
	if event.OwnerHome(p.Channel) || event.Owner == "" {
		return send(ctx, p)
	}
	params := Event{"channel": p.Channel, "user": event.Owner, "text": p.Text}
	if p.Thread != "" {
		params["thread_ts"] = p.Thread
	}
	r, err := call(ctx, "chat.postEphemeral", params)
	var problem *slack.Problem
	if !errors.As(err, &problem) {
		return slack.Receipt{OK: err == nil && r["ok"] == true}, err
	}
	if problem.Code == "ratelimited" {
		return slack.Receipt{RateLimited: true, RetryAfter: problem.Delay}, nil
	}
	if strings.HasPrefix(p.Channel, "C") || strings.HasPrefix(p.Channel, "G") {
		p.Text += "\nOrigem: <#" + p.Channel + ">"
		p.Blocks = []Event{{"type": "markdown", "text": p.Text}}
	}
	p.Channel, p.Thread = event.BotDM, e.Str("mirror_thread_ts")
	return send(ctx, p)
}
func (r Runtime) mark(ctx context.Context, s slack.Client, e Event, warning bool) {
	if e.Str("kind") == "system_notice" || e.Has("_menu_click") {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	name := "white_check_mark"
	if warning {
		name = "warning"
	}
	for _, prev := range []string{"eyes", "warning", "white_check_mark"} {
		if prev != name {
			_, _ = s.Call(ctx, "reactions.remove", Event{"channel": e.Str("channel"), "timestamp": e.Str("ts"), "name": prev})
		}
	}
	_ = listen.React(ctx, s.Do, e, name)
	_, _ = s.Call(ctx, "assistant.threads.setStatus", Event{"channel_id": e.Str("channel"), "thread_ts": event.Thread(e), "status": ""})
}
