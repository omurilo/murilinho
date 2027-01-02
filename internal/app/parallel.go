package app

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/review"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// A message that arrives after the steering window, while the same thread is
// busy, waits its turn. One that only asks something runs at once, see
// parallel_auto.go. For the others the owner may instead run it at once in a session of
// its own. Not answering keeps the queue order.
const parallelPrompt = "\nPEDIDO PARALELO. O proprietário mandou este pedido enquanto outro da mesma thread ainda roda em outra sessão, e escolheu não esperar. Você tem o histórico da thread e o contexto compartilhado, mas não vê o que o outro pedido está fazendo agora. Não repita o trabalho dele nem presuma que ele terminou. Se este pedido depender do resultado do outro, confira o estado atual antes de agir e, se não der para confirmar, diga isso e use outcome blocked."

func offerParallel(tx *sql.Tx, id int64, e Event, now float64) error {
	if !event.FromOwner(e) || e.Has("_review_resume") || e.Has("_menu_click") || e.Has("_auto_resume_authorization_id") {
		return nil
	}
	_, err := tx.Exec(`INSERT OR IGNORE INTO parallel_jobs(job_id,state,created,updated) SELECT j.id,'ask',?1,?1 FROM jobs j
 WHERE j.id=?2 AND j.status='pending' AND j.parent_id IS NULL AND j.error IS NULL
 AND NOT EXISTS(SELECT 1 FROM go_background b WHERE b.job_id=j.id)
 AND EXISTS(SELECT 1 FROM jobs a WHERE a.conversation=j.conversation AND a.id<j.id AND a.status='running')`, now, id)
	return err
}

func parallelBlocks(id, busy int64, subject string) []Event {
	plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
	value := strconv.FormatInt(id, 10)
	text := fmt.Sprintf("O pedido #%d ainda está rodando nesta conversa. O que faço com o #%d?", busy, id)
	if subject != "" {
		text += "\n«" + subject + "»"
	}
	return []Event{
		{"type": "section", "text": plain(text)},
		{"type": "actions", "block_id": "parallel_" + value, "elements": []Event{
			{"type": "button", "action_id": "parallel_run", "text": plain("Processar em paralelo"), "value": value, "style": "primary"},
			{"type": "button", "action_id": "parallel_wait", "text": plain("Aguardar a vez"), "value": value},
		}},
	}
}

// offer shows the question to the owner alone, one request at a time. It is
// never repeated: without it the request simply waits as before.
func (r Runtime) offer(ctx context.Context, call func(context.Context, string, map[string]any) (Event, error)) error {
	var id, busy int64
	var raw, status string
	err := r.DB.QueryRow(`SELECT j.id,j.event,j.status,coalesce((SELECT min(a.id) FROM jobs a WHERE a.conversation=j.conversation AND a.id<j.id AND a.status='running'),0)
 FROM parallel_jobs q JOIN jobs j ON j.id=q.job_id WHERE q.state='ask' ORDER BY q.job_id LIMIT 1`).Scan(&id, &raw, &status, &busy)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	e := base.Parse(raw)
	next := "asking"
	if status != "pending" || busy == 0 || e.Str("channel") == "" || !event.FromOwner(e) {
		next = "closed"
	}
	if _, err = r.DB.Exec("UPDATE parallel_jobs SET state=?,updated=? WHERE job_id=? AND state='ask'", next, store.Now(), id); err != nil || next == "closed" {
		return err
	}
	if r.consults(ctx, id, e) {
		// Its turn may have come while the model was reading.
		_, err = r.DB.Exec("UPDATE parallel_jobs SET state=?,updated=? WHERE job_id=?3 AND state='asking' AND EXISTS(SELECT 1 FROM jobs WHERE id=?3 AND status='pending')", stateConsult, store.Now(), id)
		return err
	}
	// Nothing to ask when the thread moved on in the meantime.
	if err = r.DB.QueryRow(`UPDATE parallel_jobs SET state=CASE WHEN EXISTS(SELECT 1 FROM jobs j JOIN jobs a ON a.conversation=j.conversation AND a.id<j.id AND a.status='running' WHERE j.id=?1 AND j.status='pending') THEN 'asking' ELSE 'closed' END WHERE job_id=?1 RETURNING state`, id).Scan(&next); err != nil || next == "closed" {
		return err
	}
	subject := review.Cut(strings.Join(strings.Fields(base.SafeText(e.Str("text"), 300)), " "), 120)
	blocks := parallelBlocks(id, busy, subject)
	post, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	reply, err := call(post, "chat.postEphemeral", Event{"channel": e.Str("channel"), "thread_ts": event.Thread(e), "user": event.Owner, "text": base.Map(blocks[0]["text"]).Str("text"), "blocks": blocks})
	next = "asked"
	if err != nil || reply["ok"] != true {
		next = "closed"
	}
	// A click may already have settled it.
	_, err = r.DB.Exec("UPDATE parallel_jobs SET state=?,updated=? WHERE job_id=? AND state='asking'", next, store.Now(), id)
	return err
}

// parallelClick records the owner's choice. An ephemeral message carries no
// message object, so the click is bound to the request it names instead. It
// returns the address that removes the question, to be used once and dropped.
func parallelClick(ctx context.Context, db *sql.DB, p Event) (bool, string) {
	user, team, channel, box := base.Map(p["user"]), base.Map(p["team"]), base.Map(p["channel"]), base.Map(p["container"])
	actions := base.Items(p["actions"])
	if db == nil || event.Owner == "" || event.AppID == "" || event.Team == "" || p.Str("type") != "block_actions" || p.Str("api_app_id") != event.AppID ||
		team.Str("id") != event.Team || user.Str("id") != event.Owner || channel.Str("id") == "" || box.Str("channel_id") != channel.Str("id") ||
		box.Str("type") != "message" || len(actions) != 1 || actions[0].Str("type") != "button" {
		return false, ""
	}
	a := actions[0]
	run := a.Str("action_id") == "parallel_run"
	v := a.Str("value")
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != v || a.Str("block_id") != "parallel_"+v || !run && a.Str("action_id") != "parallel_wait" {
		return false, ""
	}
	if age := store.Now() - slack.Time(a["action_ts"]); !(age >= -30 && age <= 120) {
		return false, ""
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, ""
	}
	defer tx.Rollback()
	var status, raw string
	if tx.QueryRowContext(ctx, "SELECT j.status,j.event FROM parallel_jobs q JOIN jobs j ON j.id=q.job_id WHERE q.job_id=?", id).Scan(&status, &raw) != nil {
		return false, ""
	}
	e := base.Parse(raw)
	if !event.FromOwner(e) || e.Str("channel") != channel.Str("id") {
		return false, ""
	}
	next := "wait"
	if run {
		next = "parallel"
		// The thread may have got to it already. Then there is nothing to change.
		if status != "pending" {
			next = "closed"
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE parallel_jobs SET state=?,updated=? WHERE job_id=? AND state IN ('asking','asked')", next, store.Now(), id); err != nil || tx.Commit() != nil {
		return false, ""
	}
	return true, p.Str("response_url")
}

// dismissQuestion removes the ephemeral question. Slack only allows that
// through the address sent with the click. Never store or log it.
var dismissQuestion = func(ctx context.Context, link string) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Hostname() != "hooks.slack.com" || u.User != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(`{"delete_original":true}`))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := slack.HTTP.Do(req); err == nil {
		resp.Body.Close()
	}
}
