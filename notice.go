package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// A run grant ends with its execution and is recorded in the same audit trail.
const runSource = "slack-run"

func runApproved(db *sql.DB, run int64, method string, p Event) bool {
	if releasedSecret(method, p) || providerObject(p["input"]).has("dangerouslyDisableSandbox") {
		return false
	}
	var ok bool
	return db.QueryRow("SELECT EXISTS(SELECT 1 FROM task_authorizations a JOIN job_runs r ON r.id=a.provider_run_id WHERE a.provider_run_id=? AND a.scope=? AND a.source=? AND a.status IN ('granted','consumed') AND r.finished IS NULL)", run, nativeScope, runSource).Scan(&ok) == nil && ok
}

func noticeLine(s string, n int) string {
	s, _ = maskText(strings.Join(strings.Fields(mention.ReplaceAllString(s, "")), " "))
	r := []rune(s)
	if len(r) > n {
		s = string(r[:n])
		// Half a mention would show as a raw ID.
		if i := strings.LastIndex(s, "<@"); i >= 0 && !strings.Contains(s[i:], ">") {
			s = s[:i]
		}
		return s + "…"
	}
	return s
}

var personMention = regexp.MustCompile(`<@([UW][A-Z0-9]{5,})(?:\|[^<>]*)?>`)

// people turns the person mentions of a line into elements Slack shows by
// name. Everything else stays literal, including channel and group mentions.
func people(s, style string) []Event {
	var out []Event
	text := func(s string) {
		if s == "" {
			return
		}
		e := Event{"type": "text", "text": s}
		if style != "" {
			e["style"] = Event{style: true}
		}
		out = append(out, e)
	}
	at := 0
	for _, m := range personMention.FindAllStringSubmatchIndex(s, -1) {
		text(s[at:m[0]])
		out = append(out, Event{"type": "user", "user_id": s[m[2]:m[3]]})
		at = m[1]
	}
	text(s[at:])
	return out
}

// mentioned lists, once each, the people a message notifies.
func mentioned(s string) string {
	var out []string
	for _, m := range personMention.FindAllStringSubmatch(s, -1) {
		if who := "<@" + m[1] + ">"; !panelIn(who, out...) {
			out = append(out, who)
		}
	}
	// The plain layout has a size limit, and the text itself is always complete.
	if n := len(out) - 10; n > 0 {
		return fmt.Sprintf("%s e mais %d", strings.Join(out[:10], ", "), n)
	}
	return strings.Join(out, ", ")
}

// The proposal is already masked. The description comes from the engine, so
// it is labelled as such and always shown next to the actual action.
func approvalNotice(label, proposal, request string, job, aid, minutes int64) string {
	return viewText(approvalView(label, proposal, request, job, aid, minutes))
}

// approvalView separates what the owner reads: who asks, why, and the action.
func approvalView(label, proposal, request string, job, aid, minutes int64) Event {
	p := panelDecode(proposal)
	view := Event{
		"title":   fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", label, job, aid),
		"request": noticeLine(request, 120),
		"foot":    fmt.Sprintf("Expira em %s. Também aceita autorizar #%d #%d ou negar #%d #%d.", ttlText(minutes), job, aid, job, aid),
	}
	if p.str("target") != "" && p.str("text") != "" && p["input"] == nil {
		_, body := messageNotice(p)
		view["info"], view["code"], _ = strings.Cut(body, "\n\n")
		if id := p.str("person"); personMention.MatchString("<@" + id + ">") {
			// The mention replaces the name and the ID of the first line.
			view["to"] = "<@" + id + ">"
			_, view["info"], _ = strings.Cut(view.str("info"), "\n")
		}
		// The text below is literal, so the people in it are named apart.
		view["tags"] = mentioned(p.str("text"))
		return view
	}
	in := providerObject(p["input"])
	first := func(values ...string) string {
		for _, v := range values {
			if strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	action := first(in.str("command"), p.str("command"), in.str("file_path"), in.str("notebook_path"), in.str("url"))
	if in.str("command") == "" && in.str("file_path") != "" {
		action += filePreview(in)
	}
	if changes := slackItems(p["changes"]); action == "" && len(changes) > 0 {
		var paths []string
		for _, c := range changes {
			paths = append(paths, c.str("path"))
		}
		action = strings.Join(paths, "\n")
	}
	if action == "" {
		action = panelJSON(in)
	}
	if r := []rune(action); len(r) > 900 {
		action, view["cut"] = string(r[:900]), fmt.Sprintf("[+%d caracteres, veja no painel]", len(r)-900)
	}
	view["why"], view["code"] = noticeLine(first(in.str("description"), p.str("reason")), 200), action
	return view
}

// filePreview shows what an edit removes and adds, or what a new file holds.
func filePreview(in Event) string {
	mark := func(sign, text string) string {
		if text == "" {
			return ""
		}
		return "\n" + sign + strings.ReplaceAll(strings.TrimSuffix(text, "\n"), "\n", "\n"+sign)
	}
	out := mark("- ", in.str("old_string")) + mark("+ ", in.str("new_string"))
	if out == "" {
		out = mark("+ ", in.str("content"))
	}
	if out != "" {
		out = "\n" + out
	}
	return out
}

// viewText is the plain version, used by notifications and as a fallback.
func viewText(v Event) string {
	out := v.str("title")
	if v.str("lead") != "" {
		out = v.str("lead") + "\n" + out
	}
	if v.str("request") != "" {
		out += "\nPedido: " + v.str("request")
	}
	if v.str("why") != "" {
		out += "\nMotivo, segundo o motor: " + v.str("why")
	}
	if v.str("to") != "" {
		out += "\nPara: " + v.str("to")
	}
	if v.str("info") != "" {
		out += "\n" + v.str("info")
	}
	if v.str("tags") != "" {
		out += "\nMarca no texto: " + v.str("tags")
	}
	out += "\n\n" + v.str("code")
	if v.str("cut") != "" {
		out += "\n" + v.str("cut")
	}
	if v.str("foot") != "" {
		out += "\n\n" + v.str("foot")
	}
	return out
}

// viewBlock uses rich text because its content is literal: nothing in a
// command can close the code block, mention someone or become a link. Only the
// lines around it name people.
func viewBlock(v Event) Event {
	text := func(s string, style string) Event {
		e := Event{"type": "text", "text": s}
		if style != "" {
			e["style"] = Event{style: true}
		}
		return e
	}
	line := func(parts ...Event) Event { return Event{"type": "rich_text_section", "elements": parts} }
	out := []Event{}
	if v.str("lead") != "" {
		out = append(out, line(people(v.str("lead")+"\n", "")...))
	}
	title := line(text(v.str("title")+"\n", "bold"))
	if v.str("ping") != "" {
		// Without a mention, Slack may not notify a reply in a thread.
		title = line(Event{"type": "user", "user_id": v.str("ping")}, text(" "+v.str("title")+"\n", "bold"))
	}
	out = append(out, title)
	for _, f := range [][2]string{{"request", "Pedido: "}, {"why", "Motivo, segundo o motor: "}, {"to", "Para: "}, {"info", ""}, {"tags", "Marca no texto: "}} {
		if v.str(f[0]) == "" {
			continue
		}
		parts := people(v.str(f[0])+"\n", "")
		if f[0] == "info" {
			// It may carry a name someone chose. Only "to" says who receives.
			parts = []Event{text(v.str("info")+"\n", "")}
		}
		if f[1] != "" {
			parts = append([]Event{text(f[1], "bold")}, parts...)
		}
		out = append(out, line(parts...))
	}
	if strings.TrimSpace(v.str("code")) != "" {
		out = append(out, Event{"type": "rich_text_preformatted", "elements": []Event{text(v.str("code"), "")}})
	}
	if v.str("cut") != "" {
		out = append(out, line(text(v.str("cut")+"\n", "italic")))
	}
	if v.str("foot") != "" {
		out = append(out, line(text(v.str("foot"), "italic")))
	}
	return Event{"type": "rich_text", "elements": out}
}

// waiting tells the original thread that a decision is pending.
func (r Runtime) waiting(ctx context.Context, e Event, job int64, n *narrator, ask func() bool) bool {
	where := "na DM"
	place, _ := approvalPlace(e)
	if place == e.str("channel") {
		where = "aqui"
	} else if place != botDM {
		where = "no canal de trabalho"
	}
	if slackOwnerRequest(e) {
		n.wait("aguardando tua aprovação " + where + "…")
	} else {
		n.wait("aguardando aprovação…")
	}
	defer n.wait("")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if where != "aqui" && slackOwnerRequest(e) {
		go r.point(ctx, (Slack{Root: r.Root}).request, e, job, panelNow())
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
		if talkUntil(r.DB, j.Conversation) == 0 || !released() {
			continue
		}
		_ = transaction(r.DB, func(tx *sql.Tx) error {
			var aid int64
			if err := tx.QueryRow("SELECT id FROM task_authorizations WHERE job_id=? AND provider_run_id=? AND scope=? AND status='pending'", j.ID, run, nativeScope).Scan(&aid); err != nil {
				return err
			}
			_, err := decideGrant(tx, j.ID, aid, "grant", talkSource, "")
			return err
		})
	}
}

// point leaves, in a thread other people can read, a note only the owner sees
// with the link to the approval.
func (r Runtime) point(ctx context.Context, api slackRequest, e Event, job int64, since float64) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for range 60 {
		var ch, ts string
		if r.DB.QueryRow(`SELECT json_extract(event,'$.channel'),json_extract(event,'$.delivery_ts') FROM jobs
 WHERE event_key LIKE 'notice:approval:%' AND json_extract(event,'$.approval_job')=? AND status='done' AND created>=? AND json_extract(event,'$.approver') IS NULL AND json_extract(event,'$.delivery_ts') IS NOT NULL ORDER BY id DESC LIMIT 1`, job, since).Scan(&ch, &ts) == nil {
			link, err := api(ctx, "bot_token", "chat.getPermalink", Event{"channel": ch, "message_ts": ts})
			if err == nil && link.str("permalink") != "" {
				_, _ = api(ctx, "bot_token", "chat.postEphemeral", Event{"channel": e.str("channel"), "thread_ts": e.thread(), "user": owner, "text": "Preciso da tua aprovação para continuar: <" + link.str("permalink") + "|abrir o pedido>"})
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
func (r Runtime) settle(ctx context.Context, api slackRequest) error {
	var notice, aid, job, tries int64
	var raw, status, source string
	err := r.DB.QueryRow(`SELECT n.id,n.event,a.id,a.job_id,a.status,a.source,coalesce(json_extract(n.event,'$._settle_tries'),0) FROM task_authorizations a
 JOIN jobs n ON n.event_key='notice:approval:'||a.id AND n.kind='system_notice' AND n.status='done'
 WHERE a.scope=? AND a.status IN ('granted','consumed','denied','revoked') AND a.created>? AND json_extract(n.event,'$.delivery_ts') IS NOT NULL
 AND json_extract(n.event,'$._tidy')=1 AND coalesce(json_extract(n.event,'$._settle_after'),0)<=?
 ORDER BY a.id LIMIT 1`, nativeScope, panelNow()-86400, panelNow()).Scan(&notice, &raw, &aid, &job, &status, &source, &tries)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	e := panelDecode(raw)
	method, update := settled(e.str("channel"), e.str("delivery_ts"), status, source, job, aid)
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err = api(call, "bot_token", method, update)
	if ctx.Err() != nil {
		return nil
	}
	if slackUnanswered(err) {
		_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._settle_after',?) WHERE id=?", panelNow()+slackRetry(err), notice)
		return err
	}
	var problem *slackProblem
	gone := errors.As(err, &problem) && problem.Code == "message_not_found"
	if err == nil || gone || tries+1 >= lapseTries {
		_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._tidy',0) WHERE id=?", notice)
		return err
	}
	_, err = r.DB.Exec("UPDATE jobs SET event=json_set(event,'$._settle_tries',?,'$._settle_after',?) WHERE id=?", tries+1, panelNow()+float64(tries+1)*30, notice)
	return err
}

func settled(channel, ts, status, source string, job, aid int64) (string, Event) {
	text := ""
	switch {
	case status == "denied":
		text = "Ação bloqueada"
	case status != "revoked" && source == talkSource:
		text = "Conversa liberada. Para parar, envie liberar encerrar nesta thread"
	default:
		return "chat.delete", Event{"channel": channel, "ts": ts}
	}
	return "chat.update", Event{"channel": channel, "ts": ts, "text": fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", text, job, aid), "blocks": []Event{}}
}
