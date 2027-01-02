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

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/remote"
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
	id := item.Str("id")
	now := store.Now()
	if kind == "agent_message" || kind == "text" {
		if !complete && kind != "text" {
			return nil
		}
		msg, _ := splitHandoff(item.Str("text"))
		if msg == "" {
			return nil
		}
		_, err := tx.Exec("INSERT INTO progress(job_id,at,kind,label) VALUES(?,?,'message',?)", job, now, panelText(msg, 4000))
		return err
	}
	if kind == "tool_result" {
		id = item.Str("tool_use_id")
	}
	if id == "" {
		return nil
	}
	state := "running"
	if complete {
		state = "completed"
		if item.Str("status") == "failed" || item.Has("is_error") || item.Has("exit_code") {
			state = "failed"
		}
	}
	op := stepTitle(item)
	known := true
	if kind == "tool_result" {
		err := tx.QueryRow("SELECT operation FROM execution_steps WHERE run_id=? AND provider_id=?", run, id).Scan(&op)
		if known = err == nil; !known {
			if err != sql.ErrNoRows {
				return err
			}
			op = "Resultado de ferramenta"
		}
	}
	if _, err := tx.Exec(`INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,exit_code,may_mutate,first_seen,updated)
 VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,provider_id) DO UPDATE SET status=excluded.status,exit_code=excluded.exit_code,updated=excluded.updated`, job, run, id, kind, op, state, item["exit_code"], kind != "web_search", now, now); err != nil {
		return err
	}
	raw, masked := stepInput(item)
	input, hidIn, cutIn := recordPart(raw, recordInput)
	output, hidOut, cutOut := recordPart(stepOutput(item), recordOutput)
	note := ""
	switch {
	case !known:
		note = orphanNote
	case rules.RecordsSecret(item):
		note = secretNote
	}
	if note != "" {
		output = ""
	}
	// The result of a tool arrives without its command, so the note left by the
	// command decides whether that output may be kept.
	if _, err := tx.Exec(`INSERT INTO execution_payloads(run_id,provider_id,job_id,input_text,output_text,cwd,kind,redacted,input_truncated,output_truncated,note,updated)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,provider_id) DO UPDATE SET output_text=CASE WHEN execution_payloads.note<>'' THEN '' ELSE excluded.output_text END,redacted=max(execution_payloads.redacted,excluded.redacted),output_truncated=excluded.output_truncated,updated=excluded.updated`, run, id, job, input, output, panelText(item.Str("cwd"), 512), kind, masked || hidIn || hidOut || note != "", cutIn, cutOut, note, now); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE job_runs SET tool_seen=1,heartbeat=?,stage=? WHERE id=?", now, op, run); err != nil {
		return err
	}
	_, err := tx.Exec("INSERT INTO progress(job_id,at,kind,label) VALUES(?,?,'tool',?)", job, now, op+" · "+state)
	return err
}

func notifyReview(tx *sql.Tx, j Job, cause string) error {
	// The approval message itself turns into the alert, if it reached Slack.
	if cause == causeLapsed && len(j.Events) > 0 && panelOwner(j.Events[0]) {
		var shown bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM jobs WHERE event_key=(SELECT 'notice:approval:'||max(id) FROM task_authorizations WHERE job_id=? AND scope=?) AND status IN ('ready','sending','done'))", j.ID, nativeScope).Scan(&shown); err != nil || shown {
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
	case cause == causeDanger:
		msg = "Um comando foi bloqueado porque parece ataque ou prompt injection. Confira a origem antes de retomar."
	case cause == causeLapsed:
		msg = "A aprovação venceu sem resposta. Retome pelo painel para ela ser pedida de novo."
	case cause == causeTime:
		msg = timeNotice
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
	ch, thread := eventDestination(e)
	if slackPersonal(e) {
		ch = botDM
		thread = ""
		_ = r.DB.QueryRow("SELECT thread_ts FROM thread_routes WHERE conversation=?", eventConversation(e)).Scan(&thread)
	}
	var port string
	_ = r.DB.QueryRow("SELECT value FROM config WHERE key='monitor_port'").Scan(&port)
	page := "http://127.0.0.1:" + port
	if remote, err := remote.Ask(r.Root, Event{"action": "status"}); err == nil && remote.Has("ready") && strings.HasPrefix(remote.Str("url"), "https://") {
		page = strings.TrimSuffix(remote.Str("url"), "/")
	}
	subject := strings.NewReplacer("<", "", " >", "", ">", "", "@", "", "\n", " ").Replace(panelClean(e.Str("text"), 100))
	body := fmt.Sprintf("⚠️ Pedido #%d em revisão · %s\n%s. %s\n<%s/#job-%d|Abrir detalhes>", id, subject, reason, msg, page, id)
	blocks := []Event{{"type": "markdown", "text": body}}
	if reason == causeTime {
		body = fmt.Sprintf("⏱️ Pedido #%d parou pelo tempo · %s\n%s\n<%s/#job-%d|Abrir detalhes>", id, subject, msg, page, id)
		blocks = []Event{{"type": "markdown", "text": body}}
		if ownerHome(ch) && panelOwner(e) {
			blocks = continueBlocks(body, id)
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
		if !ownerHome(ch) {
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
			if m.Str("user") == botUser && slack.Time(m["ts"]) >= since && (strings.Contains(text, fmt.Sprintf("Pedido #%d em revisão", id)) || strings.Contains(text, fmt.Sprintf("Pedido #%d parou pelo tempo", id))) {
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
	if ownerHome(p.Channel) || owner == "" {
		return send(ctx, p)
	}
	params := Event{"channel": p.Channel, "user": owner, "text": p.Text}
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
	p.Channel, p.Thread = botDM, e.Str("mirror_thread_ts")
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
	_ = slackReaction(ctx, s.Do, e, name)
	_, _ = s.Call(ctx, "assistant.threads.setStatus", Event{"channel_id": e.Str("channel"), "thread_ts": eventThread(e), "status": ""})
}
